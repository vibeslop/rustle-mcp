package h264

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

const (
	sliceP = iota
	sliceB
	sliceI
)

// weight scales a prediction and shifts it.
type weight struct{ scale, offset int32 }

// slice is a slice's header (7.3.3) and its lists of reference pictures.
type slice struct {
	*sps
	*pps
	number int32 // of the slice within its picture, from 1
	// part is what of a frame it is of: the top field, the bottom one or both. pairs is whether
	// macroblocks come in pairs that are each fields or not.
	part     uint8
	pairs    bool
	first    int
	kind     int
	idr      bool
	refIDC   int
	frameNum int
	idrID    int
	pocLSB   int
	deltaPOC [2]int32
	spatial  bool
	counts   [2]int
	// weights are explicit ones by list, reference and plane; weighing says whether there
	// are any, and shift their precision for luma and chroma.
	weighing bool
	weights  [2][32][3]weight
	shift    [2]int
	// implicit weights of list 1 by reference of list 0 and 1, in bi-prediction.
	implicit *[32][32]int16

	reorder    [2][]command
	noOutput   bool
	longTerm   bool
	adaptive   bool
	marking    []command
	cabacTable int
	qp         int
	// unfiltered is disable_deblocking_filter_idc; alpha and beta are offsets.
	unfiltered  int
	alpha, beta int
	// parts are the fields of the reference pictures in lists that are meant.
	lists [2][32]*picture
	parts [2][32]uint8
	// distance is, for temporal direct, how far along each reference's motion the picture is.
	distance [32]int32
	// long is which references are long-term, and pocs where they are in display order, as now
	// is where this is: these can change while it is decoded.
	long    [2][32]bool
	pocs    [2][32][2]int32
	now     [2]int32
	crooked bool    // see decoder
	data    *reader // what follows the header
}

type command struct {
	op   uint32
	a, b int
}

// Parts of a frame.
const (
	topField = 1 + iota
	bottomField
	wholeFrame
)

// lined is whether a slice is of a field, whose rows are every other one of a frame.
func (s *slice) lined() bool { return s.part != wholeFrame }

var errSlice = damaged("slice")

// header reads a slice's header. It leaves r at the first macroblock.
func (d *decoder) header(r *reader, refIDC int, idr bool) (*slice, error) {
	s := &slice{refIDC: refIDC, idr: idr, part: wholeFrame}
	s.first = int(r.UE())
	kind := r.UE()
	if kind > 9 {
		return nil, errSlice
	}
	if kind %= 5; kind > 2 {
		return nil, fmt.Errorf("H.264 switching slices: %w", codec.ErrUnsupported)
	}
	s.kind = int(kind)
	id := r.UE()
	if id > 255 || d.pictures[id] == nil {
		return nil, errSlice
	}
	s.pps = d.pictures[id]
	s.sps = d.sequences[s.pps.sps]
	if s.sps == nil {
		return nil, errSlice
	}
	s.frameNum = int(r.U(s.frameNumBits))
	if s.fields && r.Flag() {
		s.part = topField + uint8(r.U(1))
	}
	s.pairs = s.mixed && !s.lined()
	size := s.mbWidth * s.mbHeight
	if s.pairs || s.lined() {
		size /= 2
	}
	if s.first >= size {
		return nil, errSlice
	}
	if idr {
		s.idrID = int(r.UE())
	}
	switch {
	case s.pocType == 0:
		s.pocLSB = int(r.U(s.pocBits))
		if s.bottomFieldPicOrder && !s.lined() {
			s.deltaPOC[0] = r.SE()
		}
	case s.pocType == 1 && !s.deltaPicOrderAlwaysZero:
		s.deltaPOC[0] = r.SE()
		if s.bottomFieldPicOrder && !s.lined() {
			s.deltaPOC[1] = r.SE()
		}
	}
	if s.redundant && r.UE() > 0 {
		return nil, nil // a copy of a slice, for when that is lost
	}
	if s.kind == sliceB {
		s.spatial = r.Flag()
	}
	if s.kind != sliceI {
		s.counts = s.refs
		if r.Flag() {
			s.counts[0] = int(r.UE()) + 1
			if s.kind == sliceB {
				s.counts[1] = int(r.UE()) + 1
			}
		}
		if s.kind == sliceP {
			s.counts[1] = 0
		}
		if s.counts[0] > 32 || s.counts[1] > 32 {
			return nil, errSlice
		}
		for l := range s.kind + 1 {
			if !r.Flag() {
				continue
			}
			for {
				op := r.UE()
				if op == 3 {
					break
				}
				if op > 2 || len(s.reorder[l]) > 32 || r.Over() {
					return nil, errSlice
				}
				s.reorder[l] = append(s.reorder[l], command{op: op, a: int(r.UE())})
			}
		}
		if s.kind == sliceP && s.weightedP || s.kind == sliceB && s.weightedB == 1 {
			s.readWeights(r)
		}
	}
	if refIDC != 0 {
		if idr {
			s.noOutput, s.longTerm = r.Flag(), r.Flag()
		} else if s.adaptive = r.Flag(); s.adaptive {
			for {
				c := command{op: r.UE()}
				if c.op == 0 {
					break
				}
				if c.op > 6 || len(s.marking) > 64 || r.Over() {
					return nil, errSlice
				}
				if c.op != 5 {
					c.a = int(r.UE())
				}
				if c.op == 3 {
					c.b = int(r.UE())
				}
				s.marking = append(s.marking, c)
			}
		}
	}
	if s.cabac && s.kind != sliceI {
		if s.cabacTable = int(r.UE()) + 1; s.cabacTable > 3 {
			return nil, errSlice
		}
	}
	s.qp = s.pps.qp + int(r.SE())
	if s.deblockingControl {
		s.unfiltered = int(r.UE())
		if s.unfiltered != 1 {
			s.alpha, s.beta = int(r.SE())*2, int(r.SE())*2
		}
	}
	if r.Over() || s.qp < 48-6*s.depths[0] || s.qp > 51 || s.unfiltered > 2 || max(s.alpha, s.beta) > 12 || min(s.alpha, s.beta) < -12 {
		return nil, errSlice
	}
	return s, nil
}

func (s *slice) readWeights(r *reader) {
	s.weighing = true
	s.shift[0] = int(r.UE() & 7)
	if s.chroma != 0 {
		s.shift[1] = int(r.UE() & 7)
	}
	for l := range s.kind + 1 {
		for i := range s.counts[l] {
			w := &s.weights[l][i]
			*w = [3]weight{{1 << s.shift[0], 0}, {1 << s.shift[1], 0}, {1 << s.shift[1], 0}}
			if r.Flag() {
				w[0] = weight{int32(int8(r.SE())), int32(int8(r.SE()))}
			}
			if s.chroma != 0 && r.Flag() {
				w[1] = weight{int32(int8(r.SE())), int32(int8(r.SE()))}
				w[2] = weight{int32(int8(r.SE())), int32(int8(r.SE()))}
			}
		}
	}
}

// order is the place of a picture's fields in display order (8.2.1); those of a frame's parts
// that aren't in it have no meaning.
func (d *decoder) order(s *slice) [2]int32 {
	if s.pocType == 0 {
		if s.idr {
			d.pocMSB, d.pocLSB = 0, 0
		}
		span := 1 << s.pocBits
		msb := d.pocMSB
		if s.pocLSB < d.pocLSB && d.pocLSB-s.pocLSB >= span/2 {
			msb += span
		} else if s.pocLSB > d.pocLSB && s.pocLSB-d.pocLSB > span/2 {
			msb -= span
		}
		if s.refIDC != 0 {
			d.pocMSB, d.pocLSB = msb, s.pocLSB
		}
		return [2]int32{int32(msb + s.pocLSB), int32(msb+s.pocLSB) + s.deltaPOC[0]}
	}
	if s.idr {
		d.frameOffset = 0
	} else if d.lastNumber > s.frameNum {
		d.frameOffset += 1 << s.frameNumBits
	}
	at := d.frameOffset + s.frameNum
	if s.pocType == 2 {
		poc := int32(2 * at)
		if s.refIDC == 0 {
			poc--
		}
		return [2]int32{poc, poc}
	}
	cycle := len(s.offsetRef)
	if cycle == 0 {
		at = 0
	}
	if s.refIDC == 0 && at > 0 {
		at--
	}
	poc := int32(0)
	if at > 0 {
		whole, part := (at-1)/cycle, (at-1)%cycle
		for i, v := range s.offsetRef {
			poc += v * int32(whole)
			if i <= part {
				poc += v
			}
		}
	}
	if s.refIDC == 0 {
		poc += s.offsetNonRef
	}
	poc += s.deltaPOC[0]
	return [2]int32{poc, poc + s.offsetBottom + s.deltaPOC[1]}
}

// place is where a part of a frame comes in display order.
func place(pocs [2]int32, part uint8) int32 {
	switch part {
	case topField:
		return pocs[0]
	case bottomField:
		return pocs[1]
	}
	return min(pocs[0], pocs[1])
}

// view is a picture, or one field of it, as a slice refers to it.
type view struct {
	*picture
	part uint8
}

// alternate picks fields from frames, those of the given parity and the others by turns, until
// one kind runs out (8.2.4.2.5). which has the fields of a picture there are to pick.
func alternate(from []*picture, part uint8, which func(*picture) uint8) (out []view) {
	at := [2]int{}
	next := func(turn int) bool {
		want := part
		if turn == 1 {
			want ^= wholeFrame
		}
		for ; at[turn] < len(from); at[turn]++ {
			if p := from[at[turn]]; which(p)&want != 0 {
				out = append(out, view{p, want})
				at[turn]++
				return true
			}
		}
		return false
	}
	for turn := 0; ; turn ^= 1 {
		if !next(turn) {
			for next(turn ^ 1) {
			}
			return out
		}
	}
}

// reference builds the slice's lists of reference pictures (8.2.4).
func (d *decoder) reference(s *slice, current *picture) error {
	if s.kind == sliceI {
		return nil
	}
	shorts, longs := func(p *picture) uint8 { return p.used &^ p.long }, func(p *picture) uint8 { return p.used & p.long }
	var short, long []*picture
	for _, p := range d.refs {
		// Whole frames are predicted from whole frames.
		if all := longs(p); all == wholeFrame || s.lined() && all != 0 {
			long = append(long, p)
		}
		if all := shorts(p); all == wholeFrame || s.lined() && all != 0 {
			short = append(short, p)
			// FrameNumWrap: numbers above this picture's are from before they wrapped.
			p.wrapped = p.frameNum
			if p.frameNum > s.frameNum {
				p.wrapped -= 1 << s.frameNumBits
			}
		}
	}
	slices.SortFunc(long, func(a, b *picture) int { return cmp.Compare(a.longIndex, b.longIndex) })
	var lists [2][]view
	add := func(l int, short []*picture) {
		if s.lined() {
			lists[l] = append(alternate(short, s.part, shorts), alternate(long, s.part, longs)...)
			return
		}
		for _, p := range slices.Concat(short, long) {
			lists[l] = append(lists[l], view{p, wholeFrame})
		}
	}
	if s.kind == sliceP {
		slices.SortFunc(short, func(a, b *picture) int { return cmp.Compare(b.wrapped, a.wrapped) })
		add(0, short)
	} else {
		var before, after []*picture
		for _, p := range short {
			if p.poc <= place(current.pocs, s.part) {
				before = append(before, p)
			} else {
				after = append(after, p)
			}
		}
		slices.SortFunc(before, func(a, b *picture) int { return cmp.Compare(b.poc, a.poc) })
		slices.SortFunc(after, func(a, b *picture) int { return cmp.Compare(a.poc, b.poc) })
		add(0, slices.Concat(before, after))
		add(1, slices.Concat(after, before))
		if len(lists[1]) > 1 && slices.Equal(lists[0], lists[1]) {
			lists[1][0], lists[1][1] = lists[1][1], lists[1][0]
		}
	}
	// Fields count double, the ones of this one's parity one more than the others.
	number, span := s.frameNum, 1<<s.frameNumBits
	if s.lined() {
		number, span = 2*number+1, 2*span
	}
	for l := range s.kind + 1 {
		// One place more than the list has, for moving pictures through.
		var list [33]view
		copy(list[:s.counts[l]], lists[l])
		predicted := number
		at := 0
		for _, c := range s.reorder[l] {
			if at >= s.counts[l] {
				return errSlice
			}
			var chosen view
			if c.op == 2 {
				chosen = s.numbered(long, c.a, func(p *picture) int { return p.longIndex }, longs)
			} else {
				if c.op == 0 {
					predicted -= c.a + 1
				} else {
					predicted += c.a + 1
				}
				predicted &= span - 1
				wanted := predicted
				if wanted > number {
					wanted -= span
				}
				chosen = s.numbered(short, wanted, func(p *picture) int { return p.wrapped }, shorts)
			}
			if chosen.picture == nil {
				chosen = d.nearest(current, s.part) // lost
				if chosen.picture == nil {
					return errSlice
				}
			}
			copy(list[at+1:s.counts[l]+1], list[at:s.counts[l]])
			list[at] = chosen
			at++
			to := at
			for from := at; from <= s.counts[l]; from++ {
				if list[from] != chosen {
					list[to] = list[from]
					to++
				}
			}
		}
		for i := range s.counts[l] {
			if list[i].picture == nil {
				list[i] = d.nearest(current, s.part)
				if list[i].picture == nil {
					return errSlice
				}
			}
			s.lists[l][i], s.parts[l][i] = list[i].picture, list[i].part
			s.long[l][i] = list[i].long&list[i].part != 0
			s.pocs[l][i] = list[i].pocs
		}
	}
	s.now = current.pocs
	if s.kind == sliceB && s.quick() {
		s.temporal(current)
	}
	return nil
}

// numbered finds the picture or field with a number, which a frame has by of.
func (s *slice) numbered(among []*picture, number int, of func(*picture) int, which func(*picture) uint8) view {
	part := s.part
	if s.lined() {
		if number&1 == 0 {
			part ^= wholeFrame
		}
		number >>= 1
	}
	for _, p := range among {
		if of(p) == number && which(p)&part != 0 {
			return view{p, part}
		}
	}
	return view{}
}

// nearest is the reference picture closest in time to current, standing in for a lost one.
func (d *decoder) nearest(current *picture, part uint8) view {
	var best *picture
	for _, p := range d.refs {
		if p.used&part == 0 {
			continue
		}
		if best == nil || max(p.poc-current.poc, current.poc-p.poc) < max(best.poc-current.poc, current.poc-best.poc) {
			best = p
		}
	}
	if best == nil && part != wholeFrame {
		part ^= wholeFrame
		for _, p := range d.refs {
			if p.used&part != 0 {
				best = p
			}
		}
	}
	return view{best, part}
}

func clip(v, low, high int32) int32 { return min(max(v, low), high) }

// scale is DistScaleFactor (8.4.1.2.3): where a picture lies between two references, by their
// places in display order. It is 256, and says so, if they share theirs or zero is long-term.
func scale(current, zero, one int32, long bool) (int32, bool) {
	tb, td := clip(current-zero, -128, 127), clip(one-zero, -128, 127)
	if td == 0 || long {
		return 256, false
	}
	tx := (16384 + max(td, -td)/2) / td
	return clip((tb*tx+32)>>6, -1024, 1023), true
}

// implicitly is the weight of the second of two references by its distance (8.4.3), of 64.
func implicitly(current, zero, one int32, long bool) int32 {
	if f, ok := scale(current, zero, one, long); ok && f>>2 >= -64 && f>>2 <= 128 {
		return f >> 2
	}
	return 32
}

// temporal prepares what depends on the distances between pictures.
func (s *slice) temporal(current *picture) {
	for i := range s.counts[0] {
		s.distance[i], _ = scale(current.poc, s.lists[0][i].poc, s.lists[1][0].poc, s.long[0][i])
	}
	if s.weightedB != 2 {
		return
	}
	s.implicit = &[32][32]int16{}
	for i := range s.counts[0] {
		for k := range s.counts[1] {
			s.implicit[i][k] = int16(implicitly(current.poc, s.lists[0][i].poc, s.lists[1][k].poc, s.long[0][i] || s.long[1][k]))
		}
	}
}
