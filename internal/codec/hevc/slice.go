package hevc

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

const (
	sliceB = iota
	sliceP
	sliceI
)

// slice is a slice segment's header (7.3.6). A dependent segment has its own segment and
// data, and takes the rest from the one before.
type slice struct {
	*pps
	kind      int
	first     bool // of its picture
	hidden    bool
	dependent bool
	// segment is the CTB the segment starts at, address the one the whole slice does.
	segment, address int
	nal, layer       int
	pocLSB           int32
	poc              int32
	short            refSet
	long             []longRef

	temporal          bool
	saoLuma, saoColor bool
	active            [2]int
	listed            [2][]int // entries of the lists when they are reordered
	noSecondMVD       bool
	contextTable      int
	fromSecond        bool // where the picture for temporal motion is
	collocated        int
	merges            int
	qp                int
	chromaQP          [3]int
	unfiltered        bool
	beta, tc          int
	acrossSlices      bool

	weighted bool
	weight   weights

	refs [2][16]*picture
	// slot and lasting are the references' own when the picture begins: they change while it
	// is decoded.
	slot    [2][16]int8
	lasting [2][16]bool

	data  []byte
	start int // the byte of data that the CTBs begin at
	// forward is whether no reference is later than the picture.
	forward bool
}

type longRef struct {
	poc        int32 // whole when full, else its low bits
	full, used bool
}

// weights are the explicit weighted prediction parameters (7.3.6.3), for each list,
// reference and plane.
type weights struct {
	shift  [3]int
	by, to [2][16][3]int32
}

func (s *slice) isIDR() bool { return s.nal == 19 || s.nal == 20 }

// isRandom is whether decoding can start here: IDR, BLA and CRA pictures.
func (s *slice) isRandom() bool { return s.nal >= 16 && s.nal <= 23 }

func (d *decoder) header(r *bitstream.Reader, nal, layer int) (*slice, error) {
	s := &slice{nal: nal, layer: layer, first: r.Flag()}
	if s.isRandom() {
		r.Flag()
	}
	id := r.UE()
	if id > 63 || d.pictures[id] == nil {
		return nil, damaged("slice without parameters")
	}
	p := d.pictures[id]
	q := p.sps
	if !s.first {
		if p.dependent {
			s.dependent = r.Flag()
		}
		s.segment = int(r.U(ceilLog(q.wide * q.high)))
		if s.segment >= q.wide*q.high {
			return nil, damaged("slice address")
		}
	}
	if s.dependent {
		if d.last == nil || d.last.pps != p {
			return nil, damaged("dependent slice")
		}
		segment := s.segment
		*s = *d.last
		s.first, s.dependent, s.segment = false, true, segment
		d.ending(r, s)
		return s, nil
	}
	s.pps, s.address = p, s.segment
	r.U(p.extraBits)
	s.kind = int(r.UE())
	if s.kind > sliceI {
		return nil, damaged("slice type")
	}
	if p.outputFlag {
		s.hidden = !r.Flag()
	}
	if !s.isIDR() {
		s.pocLSB = int32(r.U(q.pocBits))
		if !r.Flag() {
			var err error
			if s.short, err = readRefSet(r, len(q.sets), q.sets, len(q.sets)); err != nil {
				return nil, err
			}
		} else if n := len(q.sets); n > 0 {
			i := int(r.U(ceilLog(n)))
			if i >= n {
				return nil, damaged("slice header")
			}
			s.short = q.sets[i]
		}
		if q.longTerm {
			if err := s.readLong(r); err != nil {
				return nil, err
			}
		}
		if q.temporal {
			s.temporal = r.Flag()
		}
	}
	if q.sao {
		s.saoLuma = r.Flag()
		if q.chroma != 0 {
			s.saoColor = r.Flag()
		}
	}
	if s.kind != sliceI {
		if err := s.readPrediction(r); err != nil {
			return nil, err
		}
	}
	s.qp = p.qp + int(r.SE())
	s.chromaQP = p.chromaQP
	if p.sliceChromaQP {
		s.chromaQP[1] += int(r.SE())
		s.chromaQP[2] += int(r.SE())
	}
	s.unfiltered, s.beta, s.tc = p.unfiltered, p.beta, p.tc
	if p.deblockingOverride && r.Flag() {
		s.unfiltered = r.Flag()
		if !s.unfiltered {
			s.beta, s.tc = int(r.SE())*2, int(r.SE())*2
		}
	}
	s.acrossSlices = p.acrossSlices
	if p.acrossSlices && (s.saoLuma || s.saoColor || !s.unfiltered) {
		s.acrossSlices = r.Flag()
	}
	if s.qp < -(q.depth[0]-8)*6 || s.qp > 51 || max(s.beta, s.tc) > 12 || min(s.beta, s.tc) < -12 ||
		max(s.chromaQP[1], s.chromaQP[2]) > 24 || min(s.chromaQP[1], s.chromaQP[2]) < -24 {
		return nil, damaged("slice header")
	}
	d.ending(r, s)
	if r.Over() {
		return nil, damaged("slice header")
	}
	return s, nil
}

// ending skips the end of a header, up to the byte the coded data starts at.
func (d *decoder) ending(r *bitstream.Reader, s *slice) {
	if s.tiles || s.sync {
		// Where the parts of the data start, which reading them in order tells as well.
		if n := int(min(r.UE(), 1<<16)); n > 0 {
			r.At += n * (int(min(r.UE(), 31)) + 1)
		}
	}
	if s.extension {
		r.At += int(min(r.UE(), 256)) * 8
	}
	r.At = r.At&^7 + 8
}

func (s *slice) readLong(r *bitstream.Reader) error {
	q := s.sps
	listed := 0
	if len(q.longPOC) > 0 {
		listed = int(r.UE())
	}
	n := listed + int(r.UE())
	if n > 32 || listed > 32 {
		return damaged("slice header")
	}
	cycles := int32(0)
	for i := range n {
		var l longRef
		if i < listed {
			k := int(r.U(ceilLog(len(q.longPOC))))
			if k >= len(q.longPOC) {
				return damaged("slice header")
			}
			l = longRef{poc: q.longPOC[k], used: q.longUsed[k]}
		} else {
			l = longRef{poc: int32(r.U(q.pocBits)), used: r.Flag()}
		}
		if i == 0 || i == listed {
			cycles = 0
		}
		if l.full = r.Flag(); l.full {
			cycles += int32(r.UE())
			// The rest of the count is known once the picture's own is; see references.
			l.poc -= cycles<<q.pocBits + s.pocLSB
		}
		s.long = append(s.long, l)
	}
	return nil
}

// readPrediction reads what P and B slices have.
func (s *slice) readPrediction(r *bitstream.Reader) error {
	p := s.pps
	s.active = p.refs
	if r.Flag() {
		s.active[0] = int(r.UE()) + 1
		if s.kind == sliceB {
			s.active[1] = int(r.UE()) + 1
		}
	}
	lists := 2
	if s.kind == sliceP {
		s.active[1], lists = 0, 1
	}
	if s.active[0] > 16 || s.active[1] > 16 {
		return damaged("slice header")
	}
	total := 0
	for _, used := range s.short.used {
		if used {
			total++
		}
	}
	for _, l := range s.long {
		if l.used {
			total++
		}
	}
	if total == 0 {
		return damaged("slice without references")
	}
	if p.reorderLists && total > 1 {
		for l := range lists {
			if r.Flag() {
				for range s.active[l] {
					s.listed[l] = append(s.listed[l], min(int(r.U(ceilLog(total))), total-1))
				}
			}
		}
	}
	if s.kind == sliceB {
		s.noSecondMVD = r.Flag()
	}
	s.contextTable = 1
	if s.kind == sliceB {
		s.contextTable = 2
	}
	if p.cabacInit && r.Flag() {
		s.contextTable = 3 - s.contextTable
	}
	if s.temporal {
		if s.kind == sliceB {
			s.fromSecond = !r.Flag()
		}
		if s.active[one(s.fromSecond)] > 1 {
			s.collocated = int(r.UE())
		}
		if s.collocated >= s.active[one(s.fromSecond)] {
			return damaged("slice header")
		}
	}
	if s.kind == sliceP && p.weightedP || s.kind == sliceB && p.weightedB {
		s.weighted = true
		if !s.readWeights(r, lists) {
			return damaged("prediction weights")
		}
	}
	s.merges = 5 - int(r.UE())
	if s.merges < 1 || s.merges > 5 {
		return damaged("slice header")
	}
	return nil
}

func (s *slice) readWeights(r *bitstream.Reader, lists int) bool {
	w := &s.weight
	color := s.sps.chroma != 0
	w.shift[0] = int(r.UE())
	if color {
		w.shift[1] = w.shift[0] + int(r.SE())
		w.shift[2] = w.shift[1]
	}
	if w.shift[0] > 7 || w.shift[1] < 0 || w.shift[1] > 7 {
		return false
	}
	for l := range lists {
		var has [2]uint32
		for part := range 1 + one(color) {
			for i := range s.active[l] {
				has[part] |= r.U(1) << i
			}
		}
		for i := range s.active[l] {
			for plane := range 3 {
				w.by[l][i][plane] = 1 << w.shift[plane]
			}
			if has[0]>>i&1 != 0 {
				w.by[l][i][0] += r.SE()
				w.to[l][i][0] = r.SE() << (s.sps.depth[0] - 8)
			}
			if has[1]>>i&1 != 0 {
				for plane := 1; plane < 3; plane++ {
					w.by[l][i][plane] += r.SE()
					by := w.by[l][i][plane]
					to := 128 + r.SE() - 128*by>>w.shift[plane]
					w.to[l][i][plane] = min(max(to, -128), 127) << (s.sps.depth[plane] - 8)
				}
			}
			for plane := range 3 {
				if v := w.by[l][i][plane]; v < -128 || v > 255 {
					return false
				}
			}
		}
	}
	return !r.Over()
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}
