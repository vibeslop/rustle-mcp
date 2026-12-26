package hevc

import (
	"fmt"
	"math/bits"
	"slices"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

func damaged(what string) error { return fmt.Errorf("HEVC %s: %w", what, codec.ErrDamaged) }

func unsupported(what string) error { return fmt.Errorf("HEVC %s: %w", what, codec.ErrUnsupported) }

// sps is a sequence parameter set (7.3.2.2). Sizes named log are powers of two.
type sps struct {
	// chroma is chroma_format_idc; a chroma sample covers 1<<subX by 1<<subY of luma.
	chroma                                 int
	subX, subY                             int
	width, height                          int
	left, right, top, bottom               int
	depth                                  [3]int // of each plane's samples
	pocBits                                int
	reorder                                int
	layers                                 int
	logCB, logCTB, logTB, logMaxTB         int
	depthInter, depthIntra                 int
	scaled                                 bool
	scaling                                *scaling
	asymmetric, sao, temporal, strongIntra bool
	pcm, pcmUnfiltered                     bool
	pcmDepth                               [3]int
	logPCM, logMaxPCM                      int
	sets                                   []refSet
	longTerm                               bool
	longPOC                                []int32
	longUsed                               []bool
	wide, high                             int // in CTBs
	matrix, transfer, primaries            int
	full                                   bool
}

// pps is a picture parameter set (7.3.2.3).
type pps struct {
	sps                                         *sps
	sequence                                    int
	dependent, outputFlag, hideSigns, cabacInit bool
	extraBits                                   int
	refs                                        [2]int
	qp                                          int
	constrainedIntra, transformSkip, deltaQP    bool
	logQG                                       int
	chromaQP                                    [3]int
	sliceChromaQP, weightedP, weightedB, bypass bool
	tiles, sync                                 bool
	acrossTiles, acrossSlices                   bool
	deblockingOverride, unfiltered              bool
	beta, tc                                    int
	scaling                                     *scaling
	reorderLists                                bool
	logMerge                                    int
	extension                                   bool
	logSkip                                     int
	saoShift                                    [3]int
	// columns and rows are the CTBs tiles start at, and one past the last.
	columns, rows []int
	// scan is the CTBs in decoding order, place where each comes in it, tile which it is in.
	scan, place, tile []int32
}

// refSet is a short-term reference picture set (7.4.8): pictures by their distance.
type refSet struct {
	delta []int32
	used  []bool
}

func ceilLog(n int) int { return bits.Len(uint(max(n, 1) - 1)) }

func readRefSet(r *bitstream.Reader, index int, sets []refSet, count int) (refSet, error) {
	var s refSet
	add := func(delta int32, used bool) {
		if delta != 0 {
			s.delta = append(s.delta, delta)
			s.used = append(s.used, used)
		}
	}
	if index != 0 && r.Flag() {
		back := 1
		if index == count {
			back = int(r.UE()) + 1
		}
		if back > index || index-back >= len(sets) {
			return s, damaged("reference picture set")
		}
		negative := r.Flag()
		delta := int32(r.UE()) + 1
		if negative {
			delta = -delta
		}
		from := &sets[index-back]
		for i := range len(from.delta) + 1 {
			used := r.Flag()
			if used || r.Flag() {
				if i < len(from.delta) {
					add(from.delta[i]+delta, used)
				} else {
					add(delta, used)
				}
			}
		}
		// Earlier pictures first, then later ones, each from the nearest out.
		order := make([]int, len(s.delta))
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(a, b int) int {
			a32, b32 := s.delta[a], s.delta[b]
			if (a32 < 0) != (b32 < 0) {
				if a32 < 0 {
					return -1
				}
				return 1
			}
			return int(max(a32, -a32) - max(b32, -b32))
		})
		sorted := refSet{}
		for _, i := range order {
			sorted.delta = append(sorted.delta, s.delta[i])
			sorted.used = append(sorted.used, s.used[i])
		}
		s = sorted
	} else {
		before, after := r.UE(), r.UE()
		if before > 16 || after > 16 {
			return s, damaged("reference picture set")
		}
		for _, side := range [2]struct {
			n    uint32
			sign int32
		}{{before, -1}, {after, 1}} {
			at := int32(0)
			for range side.n {
				at += side.sign * (int32(r.UE()&0xffff) + 1)
				add(at, r.Flag())
			}
		}
	}
	if len(s.delta) > 16 || r.Over() {
		return s, damaged("reference picture set")
	}
	return s, nil
}

// profile skips profile_tier_level (7.3.3).
func profile(r *bitstream.Reader, layers int) {
	r.At += 88 + 8
	var has [8][2]bool
	for i := range layers - 1 {
		has[i] = [2]bool{r.Flag(), r.Flag()}
	}
	if layers > 1 {
		r.At += 2 * (8 - (layers - 1))
	}
	for i := range layers - 1 {
		if has[i][0] {
			r.At += 88
		}
		if has[i][1] {
			r.At += 8
		}
	}
}

func readSPS(rbsp []byte) (id int, _ *sps, _ error) {
	r := &bitstream.Reader{Data: rbsp}
	s := &sps{matrix: 2, transfer: 2, primaries: 2}
	r.U(4)
	s.layers = int(r.U(3)) + 1
	r.Flag()
	profile(r, s.layers)
	id = int(r.UE())
	s.chroma = int(r.UE())
	if id > 15 || s.chroma > 3 {
		return 0, nil, damaged("sequence parameters")
	}
	if s.chroma == 3 && r.Flag() {
		return 0, nil, unsupported("with separate colour planes")
	}
	if s.chroma == 1 || s.chroma == 2 {
		s.subX = 1
	}
	if s.chroma == 1 {
		s.subY = 1
	}
	s.width, s.height = int(r.UE()), int(r.UE())
	window := func() (sides [4]int) {
		for i := range sides {
			sides[i] = int(r.UE()&0xffff) << [4]int{s.subX, s.subX, s.subY, s.subY}[i]
		}
		return sides
	}
	if r.Flag() {
		w := window()
		s.left, s.right, s.top, s.bottom = w[0], w[1], w[2], w[3]
	}
	luma, chroma := int(r.UE())+8, int(r.UE())+8
	s.depth = [3]int{luma, chroma, chroma}
	if luma > 16 || chroma > 16 {
		return 0, nil, damaged("sequence parameters")
	}
	if luma > 12 || chroma > 12 {
		return 0, nil, unsupported(fmt.Sprintf("at %d bits", max(luma, chroma)))
	}
	s.pocBits = int(r.UE()) + 4
	first := s.layers - 1
	if r.Flag() {
		first = 0
	}
	for range s.layers - first {
		r.UE()
		s.reorder = int(r.UE())
		r.UE()
	}
	s.logCB = int(r.UE()) + 3
	s.logCTB = s.logCB + int(r.UE())
	s.logTB = int(r.UE()) + 2
	s.logMaxTB = s.logTB + int(r.UE())
	s.depthInter, s.depthIntra = int(r.UE()), int(r.UE())
	// The highest level allows no picture larger than this (A.4.1).
	if s.pocBits > 16 || s.reorder > 16 || s.logCTB < 4 || s.logCTB > 6 || s.logTB >= s.logCB || s.logMaxTB > min(s.logCTB, 5) ||
		s.depthInter > 4 || s.depthIntra > 4 || s.width == 0 || s.height == 0 || s.width > 16888 || s.height > 16888 || s.width*s.height > 35651584 ||
		(s.width|s.height)&(1<<s.logCB-1) != 0 || s.left+s.right >= s.width || s.top+s.bottom >= s.height {
		return 0, nil, damaged("sequence parameters")
	}
	s.wide, s.high = (s.width+1<<s.logCTB-1)>>s.logCTB, (s.height+1<<s.logCTB-1)>>s.logCTB
	if s.scaled = r.Flag(); s.scaled {
		s.scaling = defaultScaling()
		if r.Flag() {
			var err error
			if s.scaling, err = readScaling(r); err != nil {
				return 0, nil, err
			}
		}
	}
	s.asymmetric, s.sao = r.Flag(), r.Flag()
	if s.pcm = r.Flag(); s.pcm {
		luma, chroma := int(r.U(4))+1, int(r.U(4))+1
		s.pcmDepth = [3]int{luma, chroma, chroma}
		s.logPCM = int(r.UE()) + 3
		s.logMaxPCM = s.logPCM + int(r.UE())
		s.pcmUnfiltered = r.Flag()
		if luma > s.depth[0] || chroma > s.depth[1] || s.logMaxPCM > 5 {
			return 0, nil, damaged("sequence parameters")
		}
	}
	count := int(r.UE())
	if count > 64 {
		return 0, nil, damaged("sequence parameters")
	}
	for i := range count {
		set, err := readRefSet(r, i, s.sets, count)
		if err != nil {
			return 0, nil, err
		}
		s.sets = append(s.sets, set)
	}
	if s.longTerm = r.Flag(); s.longTerm {
		n := r.UE()
		if n > 32 {
			return 0, nil, damaged("sequence parameters")
		}
		for range n {
			s.longPOC = append(s.longPOC, int32(r.U(s.pocBits)))
			s.longUsed = append(s.longUsed, r.Flag())
		}
	}
	s.temporal, s.strongIntra = r.Flag(), r.Flag()
	if r.Flag() {
		s.vui(r)
	}
	if r.Flag() {
		ranges, _, _, screen := r.Flag(), r.Flag(), r.Flag(), r.Flag()
		r.U(4)
		if ranges && r.U(9) != 0 {
			return 0, nil, unsupported("range extensions")
		}
		if screen {
			return 0, nil, unsupported("screen content extensions")
		}
	}
	if r.Over() {
		return 0, nil, damaged("sequence parameters")
	}
	return id, s, nil
}

// vui reads the hints on display (annex E). Colours are what matters; the rest is read to
// find where it ends.
func (s *sps) vui(r *bitstream.Reader) {
	if r.Flag() && r.U(8) == 255 {
		r.U(32)
	}
	if r.Flag() {
		r.Flag()
	}
	if r.Flag() {
		r.U(3)
		s.full = r.Flag()
		if r.Flag() {
			s.primaries, s.transfer, s.matrix = int(r.U(8)), int(r.U(8)), int(r.U(8))
		}
	}
	if r.Flag() {
		r.UE()
		r.UE()
	}
	r.U(3)
	if r.Flag() {
		for range 4 {
			r.UE()
		}
	}
	if r.Flag() {
		r.U(32)
		r.U(32)
		if r.Flag() {
			r.UE()
		}
		if r.Flag() {
			s.buffering(r)
		}
	}
	if r.Flag() {
		r.U(3)
		for range 5 {
			r.UE()
		}
	}
}

// buffering skips hrd_parameters (E.2.2).
func (s *sps) buffering(r *bitstream.Reader) {
	nal, vcl := r.Flag(), r.Flag()
	parts := false
	if nal || vcl {
		if parts = r.Flag(); parts {
			r.U(19)
		}
		r.U(8)
		if parts {
			r.U(4)
		}
		r.U(15)
	}
	for range s.layers {
		fixed := r.Flag()
		if !fixed {
			fixed = r.Flag()
		}
		low := false
		if fixed {
			r.UE()
		} else {
			low = r.Flag()
		}
		n := uint32(1)
		if !low {
			n = min(r.UE(), 31) + 1
		}
		for _, on := range [2]bool{nal, vcl} {
			for range n {
				if !on {
					break
				}
				r.UE()
				r.UE()
				if parts {
					r.UE()
					r.UE()
				}
				r.Flag()
			}
		}
	}
}

func readPPS(rbsp []byte, sequences *[16]*sps) (id int, _ *pps, _ error) {
	r := &bitstream.Reader{Data: rbsp}
	id = int(r.UE())
	p := &pps{sequence: int(r.UE()), logSkip: 2}
	if id > 63 || p.sequence > 15 || sequences[p.sequence] == nil {
		return 0, nil, damaged("picture parameters")
	}
	s := sequences[p.sequence]
	p.sps = s
	p.dependent, p.outputFlag = r.Flag(), r.Flag()
	p.extraBits = int(r.U(3))
	p.hideSigns, p.cabacInit = r.Flag(), r.Flag()
	p.refs = [2]int{int(r.UE()) + 1, int(r.UE()) + 1}
	p.qp = 26 + int(r.SE())
	p.constrainedIntra, p.transformSkip, p.deltaQP = r.Flag(), r.Flag(), r.Flag()
	p.logQG = s.logCTB
	if p.deltaQP {
		p.logQG -= int(r.UE())
	}
	p.chromaQP = [3]int{0, int(r.SE()), int(r.SE())}
	p.sliceChromaQP, p.weightedP, p.weightedB, p.bypass = r.Flag(), r.Flag(), r.Flag(), r.Flag()
	p.tiles, p.sync = r.Flag(), r.Flag()
	if p.refs[0] > 16 || p.refs[1] > 16 || p.logQG < s.logCB || p.qp < -(s.depth[0]-8)*6 || p.qp > 51 ||
		max(p.chromaQP[1], p.chromaQP[2]) > 12 || min(p.chromaQP[1], p.chromaQP[2]) < -12 {
		return 0, nil, damaged("picture parameters")
	}
	p.columns, p.rows = []int{0, s.wide}, []int{0, s.high}
	p.acrossTiles = true
	if p.tiles {
		columns, rows := int(r.UE())+1, int(r.UE())+1
		if columns > min(s.wide, 64) || rows > min(s.high, 64) {
			return 0, nil, damaged("tiles")
		}
		even := r.Flag()
		split := func(n, size int) (at []int) {
			at = []int{0}
			for i := range n - 1 {
				if even {
					at = append(at, (i+1)*size/n)
				} else {
					at = append(at, at[i]+int(r.UE()&0xffff)+1)
				}
			}
			return append(at, size)
		}
		p.columns, p.rows = split(columns, s.wide), split(rows, s.high)
		if p.columns[columns-1] >= s.wide || p.rows[rows-1] >= s.high {
			return 0, nil, damaged("tiles")
		}
		p.acrossTiles = r.Flag()
	}
	p.acrossSlices = r.Flag()
	if r.Flag() {
		p.deblockingOverride, p.unfiltered = r.Flag(), r.Flag()
		if !p.unfiltered {
			p.beta, p.tc = int(r.SE())*2, int(r.SE())*2
		}
	}
	p.scaling = s.scaling
	if r.Flag() {
		list, err := readScaling(r)
		if err != nil {
			return 0, nil, err
		}
		if s.scaled {
			p.scaling = list
		}
	}
	p.reorderLists = r.Flag()
	p.logMerge = int(r.UE()) + 2
	p.extension = r.Flag()
	if r.Flag() {
		ranges, _, _, screen := r.Flag(), r.Flag(), r.Flag(), r.Flag()
		r.U(4)
		if ranges {
			if p.transformSkip {
				p.logSkip = int(r.UE()) + 2
			}
			if r.U(2) != 0 { // cross-component prediction or chroma QP offset list
				return 0, nil, unsupported("range extensions")
			}
			luma, chroma := int(r.UE()), int(r.UE())
			p.saoShift = [3]int{luma, chroma, chroma}
		}
		if screen {
			return 0, nil, unsupported("screen content extensions")
		}
	}
	if r.Over() || p.logMerge > s.logCTB || max(p.beta, p.tc) > 12 || min(p.beta, p.tc) < -12 || p.logSkip > 5 || max(p.saoShift[0], p.saoShift[1]) > 4 {
		return 0, nil, damaged("picture parameters")
	}
	// The order CTBs are decoded in: tile by tile, row by row (6.5.1).
	count := s.wide * s.high
	p.scan, p.place, p.tile = make([]int32, 0, count), make([]int32, count), make([]int32, count)
	for ty := range len(p.rows) - 1 {
		for tx := range len(p.columns) - 1 {
			for y := p.rows[ty]; y < p.rows[ty+1]; y++ {
				for x := p.columns[tx]; x < p.columns[tx+1]; x++ {
					at := y*s.wide + x
					p.place[at], p.tile[at] = int32(len(p.scan)), int32(ty*64+tx)
					p.scan = append(p.scan, int32(at))
				}
			}
		}
	}
	return id, p, nil
}

// scaling has the factor of each coefficient, for transforms of 4 to 32 samples and for
// intra then inter, Y, U and V.
type scaling [4][6][]uint8

// readScaling reads scaling_list_data (7.3.4).
func readScaling(r *bitstream.Reader) (*scaling, error) {
	var lists [4][6][64]uint8
	var first [4][6]uint8
	for size := range 4 {
		step := 1
		if size == 3 {
			step = 3
		}
		n := min(64, 16<<(2*size))
		for m := 0; m < 6; m += step {
			if !r.Flag() {
				back := int(r.UE()) * step
				if back > m {
					return nil, damaged("scaling lists")
				}
				if back == 0 {
					lists[size][m], first[size][m] = defaultList(size, m), 16
				} else {
					lists[size][m], first[size][m] = lists[size][m-back], first[size][m-back]
				}
				continue
			}
			next := int32(8)
			if size > 1 {
				next = r.SE() + 8
				first[size][m] = uint8(next)
			}
			for i := range n {
				next += r.SE()
				lists[size][m][i] = uint8(next)
			}
		}
	}
	if r.Over() {
		return nil, damaged("scaling lists")
	}
	// 4:4:4 has chroma of 32 samples, which takes the lists for 16.
	for _, m := range [4]int{1, 2, 4, 5} {
		lists[3][m], first[3][m] = lists[2][m], first[2][m]
	}
	return expand(&lists, &first), nil
}

func defaultList(size, m int) (list [64]uint8) {
	switch {
	case size == 0:
		for i := range 16 {
			list[i] = 16
		}
	case m < 3:
		list = scalingIntra
	default:
		list = scalingInter
	}
	return list
}

func expand(lists *[4][6][64]uint8, first *[4][6]uint8) *scaling {
	var s scaling
	for size := range 4 {
		// Lists are in scan order, of at most 8x8 places; larger ones repeat each.
		log, repeat := min(size+2, 3), max(size-1, 0)
		n := 4 << size
		for m := range 6 {
			by := make([]uint8, n*n)
			for i, p := range diagonal(log) {
				for y := range 1 << repeat {
					for x := range 1 << repeat {
						by[(int(p[1])<<repeat+y)*n+int(p[0])<<repeat+x] = lists[size][m][i]
					}
				}
			}
			if size > 1 {
				by[0] = first[size][m]
			}
			s[size][m] = by
		}
	}
	return &s
}

var defaultScaling = sync.OnceValue(func() *scaling {
	var lists [4][6][64]uint8
	var first [4][6]uint8
	for size := range 4 {
		for m := range 6 {
			lists[size][m], first[size][m] = defaultList(size, m), 16
		}
	}
	return expand(&lists, &first)
})
