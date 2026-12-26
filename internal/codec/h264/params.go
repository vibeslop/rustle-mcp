package h264

import (
	"fmt"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// sps is a sequence parameter set (7.3.2.1): what holds for a whole stretch of video.
type sps struct {
	profile, constraints, level int
	frameNumBits                int
	pocType, pocBits            int
	deltaPicOrderAlwaysZero     bool
	offsetNonRef, offsetBottom  int32
	offsetRef                   []int32
	refFrames                   int
	gaps                        bool
	mbWidth, mbHeight           int
	// chroma is 0 for none, 1 for 4:2:0, 2 for 4:2:2 and 3 for 4:4:4; depths are the bits of a
	// sample of luma and of chroma.
	chroma int
	depths [2]int
	// lossless is whether blocks with the least QP are kept as they are.
	lossless bool
	// fields is whether pictures may be interlaced: whole ones, or (mixed) pairs of macroblocks.
	fields, mixed bool
	direct8x8     bool
	// cropping, in luma samples.
	left, right, top, bottom int
	// scaling is nil when the sequence says nothing on it.
	scaling *scaling
	// reorder is how many pictures may come before one that is shown ahead of them, and
	// buffer how many the decoder holds.
	reorder, buffer int
	// steady is that pictures nearly always come in the order they are shown, though nothing says
	// so: one that follows the last shown needn't wait.
	steady                      bool
	matrix, transfer, primaries int
	full                        bool
	aspect                      [2]int
}

// pps is a picture parameter set (7.3.2.2).
type pps struct {
	sps                 int
	cabac               bool
	bottomFieldPicOrder bool
	refs                [2]int
	weightedP           bool
	weightedB           int
	qp                  int
	chromaQP            [2]int
	deblockingControl   bool
	constrainedIntra    bool
	redundant           bool
	transform8x8        bool
	scaling             *scaling
}

// quick is whether macroblocks can decode it, which knows nothing but what most video is.
func (s *sps) quick() bool {
	return s.chroma == 1 && s.depths == [2]int{8, 8} && !s.fields && !s.lossless
}

// scaling holds the weights of the coefficients, in zigzag order: intra Y, U, V, then inter,
// and for blocks of 8x8 intra Y, inter Y, intra U, inter U, intra V, inter V.
type scaling struct {
	four  [6][16]uint8
	eight [6][64]uint8
}

var defaultFour = [2][16]uint8{
	{6, 13, 13, 20, 20, 20, 28, 28, 28, 28, 32, 32, 32, 37, 37, 42},
	{10, 14, 14, 20, 20, 20, 24, 24, 24, 24, 27, 27, 27, 30, 30, 34},
}

var defaultEight = [2][64]uint8{
	{6, 10, 10, 13, 11, 13, 16, 16, 16, 16, 18, 18, 18, 18, 18, 23, 23, 23, 23, 23, 23, 25, 25, 25, 25, 25, 25, 25, 27, 27, 27, 27,
		27, 27, 27, 27, 29, 29, 29, 29, 29, 29, 29, 31, 31, 31, 31, 31, 31, 33, 33, 33, 33, 33, 36, 36, 36, 36, 38, 38, 38, 40, 40, 42},
	{9, 13, 13, 15, 13, 15, 17, 17, 17, 17, 19, 19, 19, 19, 19, 21, 21, 21, 21, 21, 21, 22, 22, 22, 22, 22, 22, 22, 24, 24, 24, 24,
		24, 24, 24, 24, 25, 25, 25, 25, 25, 25, 25, 27, 27, 27, 27, 27, 27, 28, 28, 28, 28, 28, 30, 30, 30, 30, 32, 32, 32, 33, 33, 35},
}

func flat() *scaling {
	s := &scaling{}
	for i := range s.four {
		for k := range s.four[i] {
			s.four[i][k] = 16
		}
	}
	for i := range s.eight {
		for k := range s.eight[i] {
			s.eight[i][k] = 16
		}
	}
	return s
}

// list reads one scaling list and reports whether there was one; def is what a list that
// asks for the default gets.
func (r *reader) list(to, def []uint8) bool {
	if !r.Flag() {
		return false
	}
	last, next := int32(8), int32(8)
	for i := range to {
		if next != 0 {
			next = (last + r.SE()) & 255
			if i == 0 && next == 0 {
				copy(to, def)
				return true
			}
		}
		if next != 0 {
			last = next
		}
		to[i] = uint8(last)
	}
	return true
}

// lists reads the matrices, falling back on those of before (nil: the defaults) where the
// first of a kind is missing, and on the one ahead of it otherwise. eights is how many lists of
// 64 there may be.
func (r *reader) lists(before *scaling, eights int) *scaling {
	s := &scaling{}
	for i := range 6 {
		def := defaultFour[i/3][:]
		if r.list(s.four[i][:], def) {
			continue
		}
		switch {
		case i%3 != 0:
			s.four[i] = s.four[i-1]
		case before != nil:
			s.four[i] = before.four[i]
		default:
			s.four[i] = defaultFour[i/3]
		}
	}
	for i := range 6 {
		if i < eights && r.list(s.eight[i][:], defaultEight[i&1][:]) {
			continue
		}
		switch {
		case i >= 2 && i < eights:
			s.eight[i] = s.eight[i-2]
		case before != nil:
			s.eight[i] = before.eight[i]
		default:
			s.eight[i] = defaultEight[i&1]
		}
	}
	return s
}

// levelBuffers is how many macroblocks of pictures a level's buffer holds (table A-1).
func levelBuffers(level int, oneB bool) int {
	switch {
	case level <= 10 || oneB:
		return 396
	case level == 11:
		return 900
	case level <= 20:
		return 2376
	case level == 21:
		return 4752
	case level <= 30:
		return 8100
	case level == 31:
		return 18000
	case level == 32:
		return 20480
	case level <= 41:
		return 32768
	case level == 42:
		return 34816
	case level == 50:
		return 110400
	case level <= 52:
		return 184320
	}
	return 696320
}

func damaged(what string) error { return fmt.Errorf("%s: %w", what, codec.ErrDamaged) }

func readSPS(rbsp []byte) (id int, _ *sps, _ error) {
	r := newReader(rbsp)
	s := &sps{profile: int(r.U(8)), constraints: int(r.U(8)), level: int(r.U(8)), chroma: 1, depths: [2]int{8, 8}, matrix: 2, transfer: 2, primaries: 2}
	id = int(r.UE())
	if id > 31 {
		return 0, nil, damaged("sequence parameters")
	}
	switch s.profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		if s.chroma = int(r.UE()); s.chroma > 3 {
			return 0, nil, damaged("sequence parameters")
		}
		if s.chroma == 3 && r.Flag() {
			return 0, nil, fmt.Errorf("H.264 with separate color planes: %w", codec.ErrUnsupported)
		}
		luma, chroma := r.UE(), r.UE()
		if luma > 6 || chroma > 6 {
			return 0, nil, damaged("sequence parameters")
		}
		s.depths = [2]int{int(luma) + 8, int(chroma) + 8}
		s.lossless = r.Flag()
		if r.Flag() {
			s.scaling = r.lists(nil, eightLists(s))
		}
	}
	s.frameNumBits = int(r.UE()) + 4
	s.pocType = int(r.UE())
	switch s.pocType {
	case 0:
		s.pocBits = int(r.UE()) + 4
	case 1:
		s.deltaPicOrderAlwaysZero = r.Flag()
		s.offsetNonRef, s.offsetBottom = r.SE(), r.SE()
		n := r.UE()
		if n > 255 {
			return 0, nil, damaged("sequence parameters")
		}
		for range n {
			s.offsetRef = append(s.offsetRef, r.SE())
		}
	}
	s.refFrames = int(r.UE())
	s.gaps = r.Flag()
	width, height := r.UE(), r.UE()
	if s.frameNumBits > 16 || s.pocBits > 16 || s.pocType > 2 || s.refFrames > 16 || width > 1023 || height > 1023 {
		return 0, nil, damaged("sequence parameters")
	}
	s.mbWidth, s.mbHeight = int(width)+1, int(height)+1
	if !r.Flag() {
		s.fields, s.mixed = true, r.Flag()
		if s.mbHeight *= 2; s.mbHeight > 1024 {
			return 0, nil, damaged("sequence parameters")
		}
	}
	s.direct8x8 = r.Flag()
	if r.Flag() {
		x, y := 1, 1
		if s.chroma == 1 || s.chroma == 2 {
			x = 2
		}
		if s.chroma == 1 {
			y = 2
		}
		if s.fields {
			y *= 2
		}
		s.left, s.right, s.top, s.bottom = int(r.UE())*x, int(r.UE())*x, int(r.UE())*y, int(r.UE())*y
		if min(s.left, s.right, s.top, s.bottom) < 0 || s.left+s.right >= s.mbWidth*16 || s.top+s.bottom >= s.mbHeight*16 {
			return 0, nil, damaged("cropping")
		}
	}
	// Without a word on it, a picture may be shown as late as the level's buffer allows.
	s.buffer = min(16, levelBuffers(s.level, s.level == 11 && s.constraints&16 != 0 && s.profile <= 88)/(s.mbWidth*s.mbHeight))
	s.buffer = max(1, s.buffer, s.refFrames)
	s.reorder = s.buffer
	if s.pocType == 2 {
		s.reorder = 0
	}
	s.steady = s.profile == 66
	if r.Flag() {
		s.vui(r)
	}
	if r.Over() {
		return 0, nil, damaged("sequence parameters")
	}
	return id, s, nil
}

func eightLists(s *sps) int {
	if s.chroma == 3 {
		return 6
	}
	return 2
}

// aspects are the shapes of a pixel that have a number (table E-1).
var aspects = [17][2]int{{}, {1, 1}, {12, 11}, {10, 11}, {16, 11}, {40, 33}, {24, 11}, {20, 11}, {32, 11}, {80, 33}, {18, 11}, {15, 11},
	{64, 33}, {160, 99}, {4, 3}, {3, 2}, {2, 1}}

// vui reads the hints on display (annex E).
func (s *sps) vui(r *reader) {
	if r.Flag() {
		if kind := r.U(8); kind == 255 {
			s.aspect = [2]int{int(r.U(16)), int(r.U(16))}
		} else if int(kind) < len(aspects) {
			s.aspect = aspects[kind]
		}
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
	if r.Flag() {
		r.U(32)
		r.U(32)
		r.Flag()
	}
	hrd := func() bool {
		if !r.Flag() {
			return false
		}
		n := min(r.UE(), 31) + 1
		r.U(8)
		for range n {
			r.UE()
			r.UE()
			r.Flag()
		}
		r.U(20)
		return true
	}
	nal, vcl := hrd(), hrd()
	if nal || vcl {
		r.Flag()
	}
	r.Flag()
	if r.Flag() {
		r.Flag()
		r.UE()
		r.UE()
		r.UE()
		r.UE()
		reorder, buffer := int(r.UE()), int(r.UE())
		if !r.Over() && reorder <= buffer && buffer <= 16 {
			s.reorder, s.buffer, s.steady = reorder, max(1, buffer, s.refFrames), false
		}
	}
}

func readPPS(rbsp []byte, sequences *[32]*sps) (id int, _ *pps, _ error) {
	r := newReader(rbsp)
	id = int(r.UE())
	p := &pps{sps: int(r.UE())}
	if id > 255 || p.sps > 31 || sequences[p.sps] == nil {
		return 0, nil, damaged("picture parameters")
	}
	p.cabac, p.bottomFieldPicOrder = r.Flag(), r.Flag()
	if r.UE() != 0 {
		return 0, nil, fmt.Errorf("H.264 slice groups: %w", codec.ErrUnsupported)
	}
	p.refs = [2]int{int(r.UE()) + 1, int(r.UE()) + 1}
	p.weightedP, p.weightedB = r.Flag(), int(r.U(2))
	p.qp = 26 + int(r.SE())
	r.SE()
	p.chromaQP[0] = int(r.SE())
	p.chromaQP[1] = p.chromaQP[0]
	p.deblockingControl, p.constrainedIntra, p.redundant = r.Flag(), r.Flag(), r.Flag()
	before := sequences[p.sps].scaling
	p.scaling = before
	if before == nil {
		p.scaling = flat()
	}
	if r.More() {
		p.transform8x8 = r.Flag()
		if r.Flag() {
			eights := 0
			if p.transform8x8 {
				eights = eightLists(sequences[p.sps])
			}
			p.scaling = r.lists(before, eights)
		}
		p.chromaQP[1] = int(r.SE())
	}
	if r.Over() || p.refs[0] > 32 || p.refs[1] > 32 || p.qp < 48-6*sequences[p.sps].depths[0] || p.qp > 51 ||
		max(p.chromaQP[0], p.chromaQP[1]) > 12 || min(p.chromaQP[0], p.chromaQP[1]) < -12 {
		return 0, nil, damaged("picture parameters")
	}
	return id, p, nil
}
