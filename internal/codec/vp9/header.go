package vp9

import (
	"fmt"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// The frames a block can be predicted from; inside is none of them, its own.
const (
	inside = iota
	last
	golden
	altref
)

const (
	switchable = 4 // the filter is chosen for each block
	largest    = 3 // transforms of 32x32
	selected   = 4 // the transform size is chosen for each block
)

const (
	useQuantizer = iota
	useLevel
	useReference
	useSkip
)

// header is a frame's uncompressed header (6.2), with what later frames inherit from it.
type header struct {
	profile                    int
	existing                   int // the kept frame to show instead of decoding one, or -1
	key, show, resilient, only bool
	intra                      bool // key or only: nothing outside the frame is referred to
	reset                      int
	layout
	refresh  uint8
	refs     [3]int
	bias     [4]uint8
	eighths  bool
	filter   uint8
	keep     bool // the probabilities, for later frames
	parallel bool
	context  int
	level    int
	sharp    int
	deltas   bool
	base     int
	plus     [3]int // to base: for luma's first coefficient, chroma's first and chroma's others
	lossless bool
	segments
	columns, rows int // logarithms of the number of tiles
	compressed    int // size of the compressed header

	refDeltas  [4]int
	modeDeltas [2]int
}

// layout is what the samples of a frame are.
type layout struct {
	width, height int
	depth         int
	subX, subY    int
	space         int
	full          bool
}

type segments struct {
	enabled, update, temporal, absolute bool
	tree                                [7]uint8
	predicted                           [3]uint8
	on                                  [8][4]bool
	data                                [8][4]int
}

func damaged(what string) error {
	return fmt.Errorf("vp9: %s: %w", what, codec.ErrDamaged)
}

// Larger than any level allows, and enough to refuse what damaged data asks for.
const most = 35651584

func (d *decoder) header(data []byte) (*header, int, error) {
	r := &bitstream.Reader{Data: data}
	h := &header{existing: -1}
	if r.U(2) != 2 {
		return nil, 0, damaged("frame marker")
	}
	h.profile = int(r.U(1)) | int(r.U(1))<<1
	if h.profile == 3 && r.Flag() {
		return nil, 0, fmt.Errorf("vp9: profile above 3: %w", codec.ErrUnsupported)
	}
	if r.Flag() {
		h.existing = int(r.U(3))
		return h, 0, nil
	}
	before := &d.before
	h.segments, h.refDeltas, h.modeDeltas = before.segments, before.refDeltas, before.modeDeltas
	h.layout = before.layout
	h.key, h.show, h.resilient = !r.Flag(), r.Flag(), r.Flag()
	if h.key {
		h.intra = true
		if err := h.start(r, true); err != nil {
			return nil, 0, err
		}
		h.refresh = 0xff
		if err := h.size(r); err != nil {
			return nil, 0, err
		}
	} else {
		h.only = !h.show && r.Flag()
		h.intra = h.only
		if !h.resilient {
			h.reset = int(r.U(2))
		}
		if h.only {
			if err := h.start(r, h.profile > 0); err != nil {
				return nil, 0, err
			}
			h.refresh = uint8(r.U(8))
			if err := h.size(r); err != nil {
				return nil, 0, err
			}
		} else {
			h.refresh = uint8(r.U(8))
			for i := range h.refs {
				h.refs[i] = int(r.U(3))
				h.bias[last+i] = uint8(r.U(1))
			}
			if err := d.sizeOfReference(h, r); err != nil {
				return nil, 0, err
			}
			h.eighths = r.Flag()
			h.filter = switchable
			if !r.Flag() {
				h.filter = [4]uint8{1, 0, 2, 3}[r.U(2)]
			}
		}
	}
	h.parallel = true
	if !h.resilient {
		h.keep, h.parallel = r.Flag(), r.Flag()
	}
	h.context = int(r.U(2))
	if h.intra || h.resilient {
		h.segments = segments{}
		h.refDeltas, h.modeDeltas = [4]int{1, 0, -1, -1}, [2]int{}
		h.bias = [4]uint8{}
	}
	h.loopFilter(r)
	h.quantizers(r)
	h.segmentation(r)
	across := ((h.width+7)>>3 + 7) >> 3
	for 64<<h.columns < across {
		h.columns++
	}
	for across>>(h.columns+1) >= 4 && r.Flag() {
		h.columns++
	}
	if r.Flag() {
		h.rows = 1 + int(r.U(1))
	}
	h.compressed = int(r.U(16))
	if r.Over() || h.compressed == 0 {
		return nil, 0, damaged("header")
	}
	return h, (r.At + 7) >> 3, nil
}

// start reads the sync code of a frame that can be decoded by itself, and its colors.
func (h *header) start(r *bitstream.Reader, colors bool) error {
	if r.U(24) != 0x498342 {
		return damaged("sync code")
	}
	h.depth, h.subX, h.subY, h.space, h.full = 8, 1, 1, 1, false
	if !colors {
		return nil
	}
	if h.profile >= 2 {
		h.depth = 10 + 2*int(r.U(1))
	}
	h.space = int(r.U(3))
	odd := h.profile&1 != 0
	if h.space != 7 {
		h.full = r.Flag()
		if odd {
			h.subX, h.subY = int(r.U(1)), int(r.U(1))
		}
	} else {
		h.full = true
		if !odd {
			return damaged("RGB in a profile without it")
		}
		h.subX, h.subY = 0, 0
	}
	if odd {
		r.U(1)
	}
	return nil
}

func (h *header) size(r *bitstream.Reader) error {
	h.width, h.height = int(r.U(16))+1, int(r.U(16))+1
	h.shownSize(r)
	return h.fits()
}

func (h *header) fits() error {
	if h.width*h.height > most {
		return fmt.Errorf("vp9: %dx%d: %w", h.width, h.height, codec.ErrUnsupported)
	}
	return nil
}

// shownSize skips the size the frame is meant to be shown at, which is only a hint.
func (h *header) shownSize(r *bitstream.Reader) {
	if r.Flag() {
		r.U(16)
		r.U(16)
	}
}

func (d *decoder) sizeOfReference(h *header, r *bitstream.Reader) error {
	for _, slot := range h.refs {
		if d.slots[slot] == nil {
			return damaged("a frame before any keyframe")
		}
	}
	found := false
	for _, slot := range h.refs {
		if r.Flag() {
			h.width, h.height = d.slots[slot].width, d.slots[slot].height
			found = true
			break
		}
	}
	if !found {
		h.width, h.height = int(r.U(16))+1, int(r.U(16))+1
	}
	h.shownSize(r)
	for _, slot := range h.refs {
		p := d.slots[slot]
		if p.depth != h.depth || p.subX != h.subX || p.subY != h.subY {
			return damaged("a reference of another kind")
		}
		if 2*h.width < p.width || 2*h.height < p.height || h.width > 16*p.width || h.height > 16*p.height {
			return damaged("a reference of another size")
		}
	}
	return h.fits()
}

func signed(r *bitstream.Reader, n int) int {
	v := int(r.U(n))
	if r.Flag() {
		return -v
	}
	return v
}

func (h *header) loopFilter(r *bitstream.Reader) {
	h.level, h.sharp = int(r.U(6)), int(r.U(3))
	h.deltas = r.Flag()
	if !h.deltas || !r.Flag() {
		return
	}
	for i := range h.refDeltas {
		if r.Flag() {
			h.refDeltas[i] = signed(r, 6)
		}
	}
	for i := range h.modeDeltas {
		if r.Flag() {
			h.modeDeltas[i] = signed(r, 6)
		}
	}
}

func (h *header) quantizers(r *bitstream.Reader) {
	h.base = int(r.U(8))
	h.lossless = h.base == 0
	for i := range h.plus {
		if r.Flag() {
			h.plus[i] = signed(r, 4)
			h.lossless = h.lossless && h.plus[i] == 0
		}
	}
}

func (h *header) segmentation(r *bitstream.Reader) {
	s := &h.segments
	s.update, s.temporal = false, false
	if s.enabled = r.Flag(); !s.enabled {
		return
	}
	chance := func() uint8 {
		if r.Flag() {
			return uint8(r.U(8))
		}
		return 255
	}
	if s.update = r.Flag(); s.update {
		for i := range s.tree {
			s.tree[i] = chance()
		}
		s.temporal = r.Flag()
		for i := range s.predicted {
			s.predicted[i] = 255
			if s.temporal {
				s.predicted[i] = chance()
			}
		}
	}
	if !r.Flag() {
		return
	}
	s.absolute = r.Flag()
	for i := range s.on {
		for j, bits := range [4]int{8, 6, 2, 0} {
			s.data[i][j] = 0
			if s.on[i][j] = r.Flag(); s.on[i][j] {
				if s.data[i][j] = int(r.U(bits)); j < 2 && r.Flag() {
					s.data[i][j] = -s.data[i][j]
				}
			}
		}
	}
}

// has reports whether a segment uses a feature.
func (s *segments) has(segment uint8, feature int) bool {
	return s.enabled && s.on[segment][feature]
}

// How many references a block may use.
const (
	one = iota
	two
	either
)

// changes reads the compressed header (6.3): how the frame's probabilities differ from those
// it started with.
func (c *coder) changes() {
	b, p, h := &c.b, &c.chances, c.h
	c.sizes = 0
	if !h.lossless {
		if c.sizes = b.Bits(2); c.sizes == largest {
			c.sizes += b.Bits(1)
		}
	}
	if c.sizes == selected {
		for size := 1; size < 4; size++ {
			for i := range p.size[size] {
				c.adjust(p.size[size][i][:size])
			}
		}
	}
	for size := 0; size <= min(c.sizes, largest); size++ {
		if b.Bits(1) == 0 {
			continue
		}
		for i := range 2 {
			for j := range 2 {
				for k := range 6 {
					for l := range contexts(k) {
						c.adjust(p.tokens[size][i][j][k][l][:])
					}
				}
			}
		}
	}
	c.adjust(p.skip[:])
	if h.intra {
		return
	}
	for i := range p.motion {
		c.adjust(p.motion[i][:])
	}
	if h.filter == switchable {
		for i := range p.filter {
			c.adjust(p.filter[i][:])
		}
	}
	c.adjust(p.inter[:])
	c.references()
	if c.pairs == either {
		c.adjust(p.compound[:])
	}
	if c.pairs != two {
		for i := range p.single {
			c.adjust(p.single[i][:])
		}
	}
	if c.pairs != one {
		c.adjust(p.pair[:])
	}
	for i := range p.mode {
		c.adjust(p.mode[i][:])
	}
	for i := range p.partition {
		c.adjust(p.partition[i][:])
	}
	c.replace(p.joint[:])
	for i := range 2 {
		c.replace(p.sign[i : i+1])
		c.replace(p.class[i][:])
		c.replace(p.small[i : i+1])
		c.replace(p.bits[i][:])
	}
	for i := range 2 {
		for j := range p.smallFraction[i] {
			c.replace(p.smallFraction[i][j][:])
		}
		c.replace(p.fraction[i][:])
	}
	if h.eighths {
		for i := range 2 {
			c.replace(p.smallEighth[i : i+1])
			c.replace(p.eighth[i : i+1])
		}
	}
}

// references reads whether blocks may be predicted from two frames, and which of the three
// is then always one of them.
func (c *coder) references() {
	bias := &c.h.bias
	c.pairs = one
	if bias[golden] == bias[last] && bias[altref] == bias[last] {
		return
	}
	switch {
	case bias[last] == bias[golden]:
		c.fixed, c.varied = altref, [2]int8{last, golden}
	case bias[last] == bias[altref]:
		c.fixed, c.varied = golden, [2]int8{last, altref}
	default:
		c.fixed, c.varied = last, [2]int8{golden, altref}
	}
	if c.b.Bits(1) != 0 {
		c.pairs = two + c.b.Bits(1)
	}
}

// contexts is how many contexts a band of coefficients has.
func contexts(band int) int {
	if band == 0 {
		return 3
	}
	return 6
}

// adjust reads changes to probabilities (6.3.3).
func (c *coder) adjust(p []uint8) {
	b := &c.b
	for i := range p {
		if b.Read(252) == 0 {
			continue
		}
		var delta int
		switch {
		case b.Bits(1) == 0:
			delta = b.Bits(4)
		case b.Bits(1) == 0:
			delta = b.Bits(4) + 16
		case b.Bits(1) == 0:
			delta = b.Bits(5) + 32
		default:
			if delta = b.Bits(7) + 64; delta >= 65+64 {
				delta = (delta-64)<<1 - 1 + b.Bits(1)
			}
		}
		v, m := int(remap[min(delta, 254)]), int(p[i])-1
		away := func(m int) int {
			switch {
			case v > 2*m:
				return v
			case v&1 != 0:
				return m - (v+1)>>1
			}
			return m + v>>1
		}
		if m<<1 <= 255 {
			p[i] = uint8(1 + away(m))
		} else {
			p[i] = uint8(255 - away(254-m))
		}
	}
}

// replace reads new probabilities for motion.
func (c *coder) replace(p []uint8) {
	for i := range p {
		if c.b.Read(252) != 0 {
			p[i] = uint8(c.b.Bits(7)<<1 | 1)
		}
	}
}
