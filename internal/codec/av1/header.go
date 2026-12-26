package av1

import (
	"fmt"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

const (
	intraFrame   = 0
	lastFrame    = 1
	last2Frame   = 2
	last3Frame   = 3
	goldenFrame  = 4
	bwdrefFrame  = 5
	altref2Frame = 6
	altrefFrame  = 7
	noFrame      = -1

	noPrimary = 7 // primary_ref_frame when a frame starts afresh

	identity    = 0
	translation = 1
	rotzoom     = 2
	affine      = 3

	segAltQ, segAltLF, segRef, segSkip, segGlobal = 0, 1, 5, 6, 7

	gmBits = 16 // fraction bits of global and local warps
)

func damaged(format string, args ...any) error {
	return fmt.Errorf("AV1 %s: %w", fmt.Sprintf(format, args...), codec.ErrDamaged)
}

func toInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// layout is what decides how large a picture's memory is.
type layout struct {
	depth, count, subX, subY int // count is of planes
}

// sequence is a sequence header (5.5).
type sequence struct {
	layout
	profile                       int
	still                         bool // a header with only what a still picture needs
	timing, equalInterval         bool
	delayBits, removalBits        int
	timeBits                      int
	points                        [32]int // operating_point_idc
	pointModels                   [32]bool
	pointCount                    int
	widthBits, heightBits         int
	maxWidth, maxHeight           int
	frameIDs                      bool
	deltaIDBits, idBits           int
	super128                      bool
	filterIntra, edgeFilter       bool
	interintra, masked, warped    bool
	dualFilter, jointComp, refMvs bool
	orderHintBits                 int
	screenTools, integerMv        int // 2 leaves it to each frame
	superres, cdef, restoration   bool
	matrix, transfer, primaries   int
	full, separateUV              bool
	filmGrain                     bool
}

func readSequence(b *bitstream.Reader) (*sequence, error) {
	s := &sequence{screenTools: 2, integerMv: 2}
	n := func(bits int) int { return int(b.U(bits)) }
	s.profile = n(3)
	b.U(1)
	s.still = b.Flag()
	if s.still {
		s.pointCount = 1
		b.U(5)
	} else {
		models := false
		if s.timing = b.Flag(); s.timing {
			b.U(32)
			b.U(32)
			if s.equalInterval = b.Flag(); s.equalInterval {
				variable(b)
			}
			if models = b.Flag(); models {
				s.delayBits = n(5) + 1
				b.U(32)
				s.removalBits, s.timeBits = n(5)+1, n(5)+1
			}
		}
		delays := b.Flag()
		s.pointCount = n(5) + 1
		for i := range s.pointCount {
			s.points[i] = n(12)
			if n(5) > 7 {
				b.U(1)
			}
			if models {
				if s.pointModels[i] = b.Flag(); s.pointModels[i] {
					b.U(s.delayBits)
					b.U(s.delayBits)
					b.U(1)
				}
			}
			if delays && b.Flag() {
				b.U(4)
			}
		}
	}
	s.widthBits, s.heightBits = n(4)+1, n(4)+1
	s.maxWidth = n(s.widthBits) + 1
	s.maxHeight = n(s.heightBits) + 1
	if !s.still {
		if s.frameIDs = b.Flag(); s.frameIDs {
			s.deltaIDBits = n(4) + 2
			s.idBits = n(3) + 1 + s.deltaIDBits
		}
	}
	s.super128, s.filterIntra, s.edgeFilter = b.Flag(), b.Flag(), b.Flag()
	if !s.still {
		s.interintra, s.masked, s.warped, s.dualFilter = b.Flag(), b.Flag(), b.Flag(), b.Flag()
		order := b.Flag()
		if order {
			s.jointComp, s.refMvs = b.Flag(), b.Flag()
		}
		if !b.Flag() {
			s.screenTools = n(1)
		}
		if s.screenTools > 0 && !b.Flag() {
			s.integerMv = n(1)
		}
		if order {
			s.orderHintBits = n(3) + 1
		}
	}
	s.superres, s.cdef, s.restoration = b.Flag(), b.Flag(), b.Flag()
	s.colors(b)
	s.filmGrain = b.Flag()
	if b.Over() {
		return nil, damaged("sequence header cut short")
	}
	if s.profile > 2 {
		return nil, fmt.Errorf("AV1 profile %d: %w", s.profile, codec.ErrUnsupported)
	}
	return s, nil
}

func (s *sequence) colors(b *bitstream.Reader) {
	s.depth, s.count = 8, 3
	if b.Flag() {
		s.depth = 10
		if s.profile == 2 && b.Flag() {
			s.depth = 12
		}
	}
	if s.profile != 1 && b.Flag() {
		s.count = 1
	}
	s.primaries, s.transfer, s.matrix = 2, 2, 2
	if b.Flag() {
		s.primaries, s.transfer, s.matrix = int(b.U(8)), int(b.U(8)), int(b.U(8))
	}
	s.subX, s.subY = 1, 1
	if s.count == 1 {
		s.full = b.Flag()
		return
	}
	if s.primaries == 1 && s.transfer == 13 && s.matrix == 0 { // sRGB
		s.full, s.subX, s.subY = true, 0, 0
	} else {
		s.full = b.Flag()
		switch {
		case s.profile == 1:
			s.subX, s.subY = 0, 0
		case s.profile == 2 && s.depth == 12:
			if s.subX = int(b.U(1)); s.subX == 1 {
				s.subY = int(b.U(1))
			} else {
				s.subY = 0
			}
		case s.profile == 2:
			s.subY = 0
		}
		if s.subX == 1 && s.subY == 1 {
			b.U(2) // where chroma sits
		}
	}
	s.separateUV = b.Flag()
}

// variable is a uvlc() number.
func variable(b *bitstream.Reader) int {
	zeros := 0
	for !b.Flag() {
		if zeros++; zeros == 32 {
			return 1<<32 - 1
		}
	}
	return int(b.U(zeros)) + 1<<zeros - 1
}

// signed is a su(1+n) number.
func signed(b *bitstream.Reader, n int) int {
	v := int(b.U(n + 1))
	return v - v>>n<<(n+1)
}

// below is a ns(n) number.
func below(b *bitstream.Reader, n int) int {
	w := floorLog2(n) + 1
	m := 1<<w - n
	v := int(b.U(w - 1))
	if v < m {
		return v
	}
	return v<<1 - m + int(b.U(1))
}

func floorLog2(n int) int {
	s := 0
	for n > 1 {
		n >>= 1
		s++
	}
	return s
}

// lasting is what a frame leaves to those that name it as their primary reference.
type lasting struct {
	features   [8][8]int16
	featuresOn [8][8]bool
	refDeltas  [8]int8
	modeDeltas [2]int8
	warps      [8]warp // gm_params
}

var fresh = lasting{refDeltas: [8]int8{1, 0, 0, 0, -1, 0, -1, -1}}

func init() {
	for i := range fresh.warps {
		fresh.warps[i] = standing
	}
}

// warp is the six parameters of an affine motion; its kind is one of identity to affine.
type warp struct {
	p    [6]int32
	kind int8
}

var standing = warp{p: [6]int32{0, 0, 1 << gmBits, 0, 0, 1 << gmBits}}

// header is a frame header (5.9).
type header struct {
	lasting
	existing                         int // the slot to show, or -1
	kind                             int
	intra, show, showable, resilient bool
	still                            bool
	noUpdate, noFinalUpdate          bool // of the probabilities
	screenTools, integerMv           bool
	id                               int
	orderHint                        int
	hints                            [8]int // OrderHints
	backward                         [8]bool
	primary                          int
	refresh                          int
	refs                             [7]int
	width, height, upscaled          int
	miCols, miRows                   int
	denominator                      int
	intrabc, precise, useRefMvs      bool
	filter                           int
	switchableMotion                 bool
	colStarts, rowStarts             []int
	colsLog2, rowsLog2               int
	updateTile, sizeBytes            int
	quant                            int // base_q_idx
	yDc, uDc, uAc, vDc, vAc          int
	matrices                         bool
	matrixLevel                      [3]int
	segments, updateMap, temporalMap bool
	segFirst                         bool // SegIdPreSkip
	lastSegment                      int
	deltaQ, deltaLF, deltaMulti      bool
	deltaQShift, deltaLFShift        int
	lossless                         [8]bool
	codedLossless                    bool
	level                            [4]int
	sharpness                        int
	deltasOn                         bool
	cdefDamping, cdefBits            int
	cdefY, cdefUV                    [8][2]int // primary and secondary strength
	cdef                             bool
	restore                          [3]int
	restoreSize                      [3]int
	txSelect                         bool
	reducedTx                        bool
	compound                         bool // reference_select
	skipMode                         bool
	skipRefs                         [2]int
	localWarp                        bool
	grain                            grain
}

// distance is how much later a is shown than b.
func (s *sequence) distance(a, b int) int {
	if s.orderHintBits == 0 {
		return 0
	}
	m := 1 << (s.orderHintBits - 1)
	return (a-b)&(m-1) - (a-b)&m
}

// header reads a frame header.
func (d *decoder) header(b *bitstream.Reader) (*header, error) {
	s := d.seq
	h := &header{existing: -1, denominator: 8, still: s.still}
	n := func(bits int) int { return int(b.U(bits)) }
	if s.still {
		h.kind, h.show, h.resilient = keyFrame, true, true
	} else {
		if b.Flag() {
			h.existing = n(3)
			if s.timeBits > 0 && !s.equalInterval {
				b.U(s.timeBits)
			}
			b.U(s.idBits)
			return h, nil
		}
		h.kind = n(2)
		if h.show = b.Flag(); h.show {
			if s.timeBits > 0 && !s.equalInterval {
				b.U(s.timeBits)
			}
			h.showable = h.kind != keyFrame
		} else {
			h.showable = b.Flag()
		}
		h.resilient = h.kind == switchFrame || h.kind == keyFrame && h.show || b.Flag()
	}
	h.intra = h.kind == keyFrame || h.kind == intraOnlyFrame
	if h.kind == keyFrame && h.show {
		for i := range d.hints {
			d.hints[i] = 0
		}
	}
	h.noUpdate = b.Flag()
	if h.screenTools = s.screenTools == 1; s.screenTools == 2 {
		h.screenTools = b.Flag()
	}
	if h.screenTools {
		if h.integerMv = s.integerMv == 1; s.integerMv == 2 {
			h.integerMv = b.Flag()
		}
	}
	if h.intra {
		h.integerMv = true
	}
	if s.frameIDs {
		h.id = n(s.idBits)
	}
	override := h.kind == switchFrame || !s.still && b.Flag()
	h.orderHint = n(s.orderHintBits)
	if h.primary = noPrimary; !h.intra && !h.resilient {
		h.primary = n(3)
	}
	if s.removalBits > 0 && b.Flag() {
		for i := range s.pointCount {
			if s.pointModels[i] {
				p := s.points[i]
				if p == 0 || p>>d.temporal&1 == 1 && p>>(d.spatial+8)&1 == 1 {
					b.U(s.removalBits)
				}
			}
		}
	}
	if h.refresh = 255; h.kind != switchFrame && !(h.kind == keyFrame && h.show) {
		h.refresh = n(8)
	}
	if (!h.intra || h.refresh != 255) && h.resilient && s.orderHintBits > 0 {
		for i := range d.hints {
			if hint := n(s.orderHintBits); hint != d.hints[i] {
				d.hints[i] = hint
				d.drop(i)
			}
		}
	}
	if h.intra {
		d.frameSize(b, h, override)
		h.renderSize(b)
		h.intrabc = h.screenTools && h.upscaled == h.width && b.Flag()
	} else {
		short := s.orderHintBits > 0 && b.Flag()
		if short {
			last := n(3)
			d.guessRefs(h, last, n(3))
		}
		for i := range h.refs {
			if !short {
				h.refs[i] = n(3)
			}
			if s.frameIDs {
				b.U(s.deltaIDBits)
			}
		}
		found := false
		if override && !h.resilient {
			for i := 0; i < len(h.refs) && !found; i++ {
				if found = b.Flag(); found {
					r := d.slots[h.refs[i]]
					if r == nil {
						return nil, damaged("size of a missing picture")
					}
					h.width, h.height = r.upscaled, r.height
					d.superres(b, h)
				}
			}
		}
		if !found {
			d.frameSize(b, h, override)
			h.renderSize(b)
		}
		h.precise = !h.integerMv && b.Flag()
		if h.filter = filterSwitchable; !b.Flag() {
			h.filter = n(2)
		}
		h.switchableMotion = b.Flag()
		h.useRefMvs = !h.resilient && s.refMvs && b.Flag()
		for i, slot := range h.refs {
			h.hints[lastFrame+i] = d.hints[slot]
			h.backward[lastFrame+i] = s.distance(d.hints[slot], h.orderHint) > 0
			r := d.slots[slot]
			if r == nil {
				return nil, damaged("reference to a missing picture")
			}
			if r.layout != s.layout || 2*h.width < r.upscaled || 2*h.height < r.height ||
				h.width > 16*r.upscaled || h.height > 16*r.height {
				return nil, damaged("reference of another kind")
			}
		}
	}
	h.noFinalUpdate = s.still || h.noUpdate || b.Flag()
	before := &fresh
	if h.primary != noPrimary {
		before = &d.slots[h.refs[h.primary]].lasting
	}
	h.lasting = *before
	h.lasting.warps = fresh.warps
	h.deltasOn = true
	if err := h.tiles(b, s); err != nil {
		return nil, err
	}
	h.quantization(b, s)
	h.segmentation(b)
	if h.quant > 0 {
		h.deltaQ = b.Flag()
	}
	if h.deltaQ {
		h.deltaQShift = n(2)
		if h.deltaLF = !h.intrabc && b.Flag(); h.deltaLF {
			h.deltaLFShift = n(2)
			h.deltaMulti = b.Flag()
		}
	}
	h.codedLossless = true
	for i := range h.lossless {
		h.lossless[i] = h.segmentQuant(i, h.quant) == 0 && h.yDc|h.uAc|h.uDc|h.vAc|h.vDc == 0
		h.codedLossless = h.codedLossless && h.lossless[i]
	}
	h.filters(b, s)
	h.txSelect = !h.codedLossless && b.Flag()
	h.compound = !h.intra && b.Flag()
	if d.pickSkipRefs(h) {
		h.skipMode = b.Flag()
	}
	h.localWarp = !h.intra && !h.resilient && s.warped && b.Flag()
	h.reducedTx = b.Flag()
	if !h.intra {
		h.globalMotion(b, &before.warps)
	}
	if s.filmGrain && (h.show || h.showable) {
		if err := d.readGrain(b, h); err != nil {
			return nil, err
		}
	}
	if b.Over() {
		return nil, damaged("frame header cut short")
	}
	return h, nil
}

// frameSize reads a frame's own size (5.9.5).
func (d *decoder) frameSize(b *bitstream.Reader, h *header, override bool) {
	h.width, h.height = d.seq.maxWidth, d.seq.maxHeight
	if override {
		h.width = int(b.U(d.seq.widthBits)) + 1
		h.height = int(b.U(d.seq.heightBits)) + 1
	}
	d.superres(b, h)
}

// superres finds the width the frame is coded in, if that is less than it is shown in.
func (d *decoder) superres(b *bitstream.Reader, h *header) {
	if d.seq.superres && b.Flag() {
		h.denominator = int(b.U(3)) + 9
	}
	h.upscaled = h.width
	h.width = (h.upscaled*8 + h.denominator/2) / h.denominator
	h.miCols, h.miRows = (h.width+7)>>3*2, (h.height+7)>>3*2
}

// renderSize skips a hint on how large to show the picture.
func (h *header) renderSize(b *bitstream.Reader) {
	if b.Flag() {
		b.U(32)
	}
}

// guessRefs works out the references that a short header leaves out, from when each picture
// is shown (7.8).
func (d *decoder) guessRefs(h *header, last, gold int) {
	for i := range h.refs {
		h.refs[i] = -1
	}
	h.refs[lastFrame-1], h.refs[goldenFrame-1] = last, gold
	var used [8]bool
	used[last], used[gold] = true, true
	var after [8]int
	for i, hint := range d.hints {
		after[i] = d.seq.distance(hint, h.orderHint)
	}
	pick := func(ref int, fits func(hint int) bool, better func(hint, than int) bool) {
		if h.refs[ref-1] >= 0 {
			return
		}
		best := -1
		for i, hint := range after {
			if !used[i] && fits(hint) && (best < 0 || better(hint, after[best])) {
				best = i
			}
		}
		if best >= 0 {
			h.refs[ref-1], used[best] = best, true
		}
	}
	later, earlier := func(hint int) bool { return hint >= 0 }, func(hint int) bool { return hint < 0 }
	latest, earliest := func(a, b int) bool { return a >= b }, func(a, b int) bool { return a < b }
	pick(altrefFrame, later, latest)
	pick(bwdrefFrame, later, earliest)
	pick(altref2Frame, later, earliest)
	for _, ref := range [5]int{last2Frame, last3Frame, bwdrefFrame, altref2Frame, altrefFrame} {
		pick(ref, earlier, latest)
	}
	first := 0
	for i := range after {
		if after[i] < after[first] {
			first = i
		}
	}
	for i := range h.refs {
		if h.refs[i] < 0 {
			h.refs[i] = first
		}
	}
}

// tiles reads how the frame is divided (5.9.15).
func (h *header) tiles(b *bitstream.Reader, s *sequence) error {
	shift := 4
	if s.super128 {
		shift = 5
	}
	log2 := func(unit, target int) int {
		k := 0
		for unit<<k < target {
			k++
		}
		return k
	}
	cols, rows := (h.miCols+1<<shift-1)>>shift, (h.miRows+1<<shift-1)>>shift
	maxWidth, maxArea := 4096>>(shift+2), 4096*2304>>(2*shift+4)
	minCols := log2(maxWidth, cols)
	least := max(minCols, log2(maxArea, rows*cols))
	split := func(count, from, most int) (starts []int, k int) {
		for k = from; k < most && b.Flag(); k++ {
		}
		size := (count + 1<<k - 1) >> k
		for at := 0; at < count; at += size {
			starts = append(starts, at<<shift)
		}
		return starts, k
	}
	uneven := func(count, most int) (starts []int, widest int) {
		for at := 0; at < count && !b.Over(); {
			starts = append(starts, at<<shift)
			size := below(b, min(count-at, most)) + 1
			widest = max(widest, size)
			at += size
		}
		return starts, widest
	}
	if b.Flag() {
		h.colStarts, h.colsLog2 = split(cols, minCols, log2(1, min(cols, 64)))
		h.rowStarts, h.rowsLog2 = split(rows, max(least-h.colsLog2, 0), log2(1, min(rows, 64)))
	} else {
		var widest int
		h.colStarts, widest = uneven(cols, maxWidth)
		h.colsLog2 = log2(1, len(h.colStarts))
		area := rows * cols
		if least > 0 {
			area >>= least + 1
		}
		h.rowStarts, _ = uneven(rows, max(area/max(widest, 1), 1))
		h.rowsLog2 = log2(1, len(h.rowStarts))
	}
	if len(h.colStarts) > 64 || len(h.rowStarts) > 64 {
		return damaged("%d by %d tiles", len(h.colStarts), len(h.rowStarts))
	}
	h.colStarts, h.rowStarts = append(h.colStarts, h.miCols), append(h.rowStarts, h.miRows)
	if h.colsLog2+h.rowsLog2 > 0 {
		h.updateTile = int(b.U(h.colsLog2 + h.rowsLog2))
		h.sizeBytes = int(b.U(2)) + 1
	}
	return nil
}

func (h *header) quantization(b *bitstream.Reader, s *sequence) {
	delta := func() int {
		if b.Flag() {
			return signed(b, 6)
		}
		return 0
	}
	h.quant = int(b.U(8))
	h.yDc = delta()
	if s.count > 1 {
		apart := s.separateUV && b.Flag()
		h.uDc, h.uAc = delta(), delta()
		if h.vDc, h.vAc = h.uDc, h.uAc; apart {
			h.vDc, h.vAc = delta(), delta()
		}
	}
	if h.matrices = b.Flag(); h.matrices {
		h.matrixLevel[0], h.matrixLevel[1] = int(b.U(4)), int(b.U(4))
		if h.matrixLevel[2] = h.matrixLevel[1]; s.separateUV {
			h.matrixLevel[2] = int(b.U(4))
		}
	}
}

func (h *header) segmentation(b *bitstream.Reader) {
	if h.segments = b.Flag(); !h.segments {
		h.features, h.featuresOn = fresh.features, fresh.featuresOn
		return
	}
	data := true
	if h.updateMap = true; h.primary != noPrimary {
		h.updateMap = b.Flag()
		h.temporalMap = h.updateMap && b.Flag()
		data = b.Flag()
	}
	if data {
		for i := range h.features {
			for j, bits := range [8]int{8, 6, 6, 6, 6, 3, 0, 0} {
				on := b.Flag()
				v, limit := 0, int(segmentationFeatureMax[j])
				if on && segmentationFeatureSigned[j] == 1 {
					v = signed(b, bits)
				} else if on {
					v = int(b.U(bits))
				}
				h.featuresOn[i][j], h.features[i][j] = on, int16(max(-limit, min(v, limit)))
			}
		}
	}
	for i := range h.features {
		for j, on := range h.featuresOn[i] {
			if on {
				h.lastSegment = i
				h.segFirst = h.segFirst || j >= segRef
			}
		}
	}
}

// segmentQuant is a segment's quantizer index where the block's or frame's is q (7.12.2).
func (h *header) segmentQuant(segment, q int) int {
	if h.segments && h.featuresOn[segment][segAltQ] {
		return max(0, min(q+int(h.features[segment][segAltQ]), 255))
	}
	return q
}

// filters reads how the finished picture is smoothed: the deblocking filter, CDEF and loop
// restoration (5.9.11, 5.9.19 and 5.9.20).
func (h *header) filters(b *bitstream.Reader, s *sequence) {
	n := func(bits int) int { return int(b.U(bits)) }
	if h.codedLossless || h.intrabc {
		h.refDeltas, h.modeDeltas = fresh.refDeltas, fresh.modeDeltas
	} else {
		h.level[0], h.level[1] = n(6), n(6)
		if s.count > 1 && h.level[0]|h.level[1] != 0 {
			h.level[2], h.level[3] = n(6), n(6)
		}
		h.sharpness = n(3)
		if h.deltasOn = b.Flag(); h.deltasOn && b.Flag() {
			for i := range h.refDeltas {
				if b.Flag() {
					h.refDeltas[i] = int8(signed(b, 6))
				}
			}
			for i := range h.modeDeltas {
				if b.Flag() {
					h.modeDeltas[i] = int8(signed(b, 6))
				}
			}
		}
	}
	h.cdefDamping = 3
	if h.cdef = !h.codedLossless && !h.intrabc && s.cdef; h.cdef {
		h.cdefDamping = n(2) + 3
		h.cdefBits = n(2)
		strengths := func() [2]int {
			first, second := n(4), n(2)
			return [2]int{first, second + second/3}
		}
		for i := range 1 << h.cdefBits {
			h.cdefY[i] = strengths()
			if s.count > 1 {
				h.cdefUV[i] = strengths()
			}
		}
	}
	if h.codedLossless && h.width == h.upscaled || h.intrabc || !s.restoration {
		return
	}
	luma, chroma := false, false
	for i := range s.count {
		h.restore[i] = int(remapLrType[n(2)])
		if h.restore[i] != restoreNone {
			luma = true
			chroma = chroma || i > 0
		}
	}
	if !luma {
		return
	}
	shift := n(1)
	if s.super128 {
		shift++
	} else if shift == 1 {
		shift += n(1)
	}
	h.restoreSize[0] = 64 << shift
	if s.subX == 1 && s.subY == 1 && chroma {
		shift -= n(1)
	}
	h.restoreSize[1], h.restoreSize[2] = 64<<shift, 64<<shift
	if shift < 0 {
		h.restoreSize[1], h.restoreSize[2] = 32, 32
	}
}

// pickSkipRefs finds the two references of blocks in skip mode, the nearest before and after
// the frame, or the two nearest before it (5.9.22).
func (d *decoder) pickSkipRefs(h *header) bool {
	if h.intra || !h.compound || d.seq.orderHintBits == 0 {
		return false
	}
	before, after, second := -1, -1, -1
	far := func(i int) int { return d.seq.distance(d.hints[h.refs[i]], h.orderHint) }
	apart := func(i, j int) int { return d.seq.distance(d.hints[h.refs[i]], d.hints[h.refs[j]]) }
	for i := range h.refs {
		if far(i) < 0 && (before < 0 || apart(i, before) > 0) {
			before = i
		} else if far(i) > 0 && (after < 0 || apart(i, after) < 0) {
			after = i
		}
	}
	if before < 0 {
		return false
	}
	if after < 0 {
		for i := range h.refs {
			if apart(i, before) < 0 && (second < 0 || apart(i, second) > 0) {
				second = i
			}
		}
		if after = second; second < 0 {
			return false
		}
	}
	h.skipRefs = [2]int{lastFrame + min(before, after), lastFrame + max(before, after)}
	return true
}

// globalMotion reads how the camera moved since each reference (5.9.24).
func (h *header) globalMotion(b *bitstream.Reader, before *[8]warp) {
	for ref := lastFrame; ref <= altrefFrame; ref++ {
		w := &h.warps[ref]
		if b.Flag() {
			if b.Flag() {
				w.kind = rotzoom
			} else if b.Flag() {
				w.kind = translation
			} else {
				w.kind = affine
			}
		}
		read := func(i int) {
			bits, precision := 12, 15
			if i < 2 {
				precision = 6
				if w.kind == translation {
					bits, precision = 9-toInt(!h.precise), 3-toInt(!h.precise)
				}
			}
			shift := gmBits - precision
			round, sub := 0, 0
			if i%3 == 2 {
				round, sub = 1<<gmBits, 1<<precision
			}
			most := 1 << bits
			v := subexpRef(2*most+1, int(before[ref].p[i])>>shift-sub+most, func(n int) int { return subexp(b, n) }) - most
			w.p[i] = int32(v<<shift + round)
		}
		if w.kind >= rotzoom {
			read(2)
			read(3)
			if w.kind == affine {
				read(4)
				read(5)
			} else {
				w.p[4], w.p[5] = -w.p[3], w.p[2]
			}
		}
		if w.kind >= translation {
			read(0)
			read(1)
		}
	}
}

// subexpRef is a number below n that is likely to be near ref (5.9.26 to 5.9.29).
func subexpRef(n, ref int, read func(n int) int) int {
	v := read(n)
	if ref<<1 <= n {
		return recenter(ref, v)
	}
	return n - 1 - recenter(n-1-ref, v)
}

func recenter(r, v int) int {
	if v > 2*r {
		return v
	}
	if v&1 == 1 {
		return r - (v+1)>>1
	}
	return r + v>>1
}

func subexp(b *bitstream.Reader, n int) int {
	for i, from := 0, 0; ; i++ {
		bits := 3
		if i > 0 {
			bits += i - 1
		}
		if n <= from+3<<bits {
			return below(b, n-from) + from
		}
		if !b.Flag() {
			return int(b.U(bits)) + from
		}
		from += 1 << bits
	}
}

// grain is how the noise of the original is made again (5.9.30).
type grain struct {
	on                       bool
	seed                     int
	points                   [3][][2]int // value and scaling
	fromLuma                 bool
	scaling, lag, shift      int
	coefficients             [3][25]int
	scaleShift               int
	mult, lumaMult, offset   [3]int
	overlap, restrictedRange bool
}

func (d *decoder) readGrain(b *bitstream.Reader, h *header) error {
	n := func(bits int) int { return int(b.U(bits)) }
	g := &h.grain
	if g.on = b.Flag(); !g.on {
		return nil
	}
	seed := n(16)
	if h.kind == interFrame && !b.Flag() {
		r := d.slots[n(3)]
		if r == nil {
			return damaged("film grain of a missing picture")
		}
		*g = r.grain
		g.seed = seed
		return nil
	}
	g.seed = seed
	points := func(most int) [][2]int {
		p := make([][2]int, min(n(4), most))
		for i := range p {
			p[i] = [2]int{n(8), n(8)}
		}
		return p
	}
	g.points[0] = points(14)
	s := d.seq
	g.fromLuma = s.count > 1 && b.Flag()
	if s.count > 1 && !g.fromLuma && !(s.subX == 1 && s.subY == 1 && len(g.points[0]) == 0) {
		g.points[1] = points(10)
		g.points[2] = points(10)
	}
	g.scaling = n(2) + 8
	g.lag = n(2)
	count := 2 * g.lag * (g.lag + 1)
	for plane := range g.coefficients {
		if plane == 0 && len(g.points[0]) == 0 || plane > 0 && !g.fromLuma && len(g.points[plane]) == 0 {
			continue
		}
		if plane == 1 || plane == 2 {
			count = 2*g.lag*(g.lag+1) + toInt(len(g.points[0]) > 0)
		}
		for i := range count {
			g.coefficients[plane][i] = n(8) - 128
		}
	}
	g.shift = n(2) + 6
	g.scaleShift = n(2)
	for plane := 1; plane < 3; plane++ {
		if len(g.points[plane]) > 0 {
			g.mult[plane], g.lumaMult[plane], g.offset[plane] = n(8)-128, n(8)-128, n(9)-256
		}
	}
	g.overlap = b.Flag()
	g.restrictedRange = b.Flag()
	return nil
}
