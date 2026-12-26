package hevc

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// What is known of each 4x4 block of luma.
const (
	isIntra      = 1 << iota
	isCoded      // its transform has coefficients
	isSkipped    // its coding unit has nothing but motion
	isUnfiltered // the filters leave it as it is
)

// The edges of a 4x4 block that the deblocking filter looks at: its left and its top one,
// where transforms or predictions meet.
const (
	leftTransform = 1 << iota
	leftPrediction
	topTransform
	topPrediction
)

const (
	part2Nx2N = iota
	part2NxN
	partNx2N
	partNxN
	part2NxnU
	part2NxnD
	partnLx2N
	partnRx2N
)

type vector struct{ x, y int16 }

// motion is how a block is predicted: a vector and a reference from each list, -1 for none.
// picture is which picture that is, whatever its place in the lists.
type motion struct {
	by           [2]vector
	ref, picture [2]int8
}

var still = motion{ref: [2]int8{-1, -1}, picture: [2]int8{-1, -1}}

// saoParams is how one plane of a CTB is adjusted after deblocking: kind 1 by bands, 2 by
// edges, 0 not at all.
type saoParams struct {
	kind, class uint8
	offsets     [4]int16
}

// coder decodes slices into a picture, and keeps what blocks need to know of each other.
type coder struct {
	bitstream.Arithmetic
	*sps
	s *slice
	p *picture

	// For each 4x4 block, across a row and then down.
	across4, down4 int
	info           []uint8
	edges          []uint8
	depths         []uint8
	modes          []uint8
	qps            []int8
	motions        []motion

	// For each CTB. address is the slice's, -1 until it is decoded.
	address []int32
	heads   []*slice
	saos    [][3]saoParams
	decoded int
	// left is how many CTBs of each row are to come, whole the rows from the top that have
	// them all, and smoothed those that are deblocked.
	left            []int
	whole, smoothed int

	// The CTB being decoded, and which of those around it can be referred to.
	ctbX, ctbY                int
	hasLeft, hasUp, hasUpLeft bool
	hasUpRight                bool
	left0, up0                bool // filtering across its left and top edges
	kept, ended               [contextCount]uint8

	// The quantizer (8.6.1). lastQP is the last coding unit's.
	qp, predictedQP, lastQP int
	deltaQP                 int
	deltaRead               bool
	planeQP                 [3]int

	unit unit

	coefficients [32 * 32]int16
	residue      [32 * 32]int32
	work         [32 * 32]int32
	predicted    [2][64 * 64]int16
	halves       [71 * 64]int16
	border       [80 * 80]uint16
	filter       filters
	candidates   [5]motion
}

// unit is the coding unit being decoded.
type unit struct {
	x, y, log int
	part      int
	intra     bool
	bypass    bool
	luma      [4]uint8 // prediction modes
	color     [4]uint8
	maxDepth  int
}

func newCoder(s *sps) *coder {
	c := &coder{sps: s, across4: s.width / 4, down4: s.height / 4}
	n := c.across4 * c.down4
	c.info, c.edges, c.depths, c.modes = make([]uint8, n), make([]uint8, n), make([]uint8, n), make([]uint8, n)
	c.qps, c.motions = make([]int8, n), make([]motion, n)
	ctbs := s.wide * s.high
	c.address, c.heads, c.saos = make([]int32, ctbs), make([]*slice, ctbs), make([][3]saoParams, ctbs)
	c.left = make([]int, s.high)
	return c
}

// begin readies for a picture.
func (c *coder) begin(p *picture) {
	c.p, c.decoded, c.whole, c.smoothed = p, 0, 0, 0
	clear(c.edges)
	clear(c.info)
	for i := range c.address {
		c.address[i] = -1
	}
	for i := range c.left {
		c.left[i] = c.wide
	}
}

// decode reads a slice segment (7.3.8).
func (c *coder) decode(s *slice) error {
	c.s = s
	data := s.data
	p := s.pps
	contexts := contexts[s.contextTable][:]
	qp := min(max(s.qp, 0), 51)
	place := int(p.place[s.segment])
	c.Learn(contexts, qp)
	c.Restart(data, s.start)
	for first := true; ; first = false {
		rs := int(p.scan[place])
		c.ctbX, c.ctbY = rs%c.wide, rs/c.wide
		if c.address[rs] >= 0 {
			return damaged("a block that comes twice") // later pictures may have used it
		}
		tile := p.tile[rs]
		same := func(dx, dy int) bool {
			x, y := c.ctbX+dx, c.ctbY+dy
			return x >= 0 && y >= 0 && x < c.wide && c.address[y*c.wide+x] == int32(s.address) && p.tile[y*c.wide+x] == tile
		}
		c.address[rs] = int32(s.address)
		c.hasLeft, c.hasUp, c.hasUpLeft, c.hasUpRight = same(-1, 0), same(0, -1), same(-1, -1), same(1, -1)
		newTile := place == 0 || p.tile[p.scan[place-1]] != tile
		newRow := p.sync && (c.ctbX == 0 || p.tile[rs-1] != tile)
		if first && !s.dependent || newTile || newRow {
			c.lastQP = s.qp
		}
		switch {
		case newTile:
			c.Learn(contexts, qp)
		case newRow:
			if c.hasUpRight {
				copy(c.States[:], c.kept[:])
			} else {
				c.Learn(contexts, qp)
			}
		case first && s.dependent:
			copy(c.States[:], c.ended[:])
		}
		c.left0, c.up0 = c.crosses(rs, -1, 0), c.crosses(rs, 0, -1)
		c.heads[rs] = s
		c.decoded++
		c.saos[rs] = [3]saoParams{}
		if s.saoLuma || s.saoColor {
			c.readSAO(rs)
		}
		if err := c.tree(c.ctbX<<c.logCTB, c.ctbY<<c.logCTB, c.logCTB, 0); err != nil {
			return err
		}
		if c.Over() {
			return damaged("slice data")
		}
		c.left[c.ctbY]--
		for c.whole < c.high && c.left[c.whole] == 0 {
			c.keep(c.whole)
			c.whole++
			// The row below is predicted from this one as it was before the filters.
			if c.whole > 1 {
				c.settle()
			}
		}
		if p.sync && (c.ctbX == 1 && p.tile[rs-1] == tile || c.ctbX > 1 && p.tile[rs-1] == tile && p.tile[rs-2] != tile) {
			copy(c.kept[:], c.States[:])
		}
		if c.End() {
			copy(c.ended[:], c.States[:])
			return nil
		}
		if place++; place == len(p.scan) {
			return damaged("slice data")
		}
		next := int(p.scan[place])
		if p.tiles && p.tile[next] != tile || p.sync && (next%c.wide == 0 || p.tile[next-1] != p.tile[next]) {
			if !c.End() {
				return damaged("slice data")
			}
			c.Restart(data, c.Raw())
		}
	}
}

// crosses is whether filters may reach from a CTB, whose slice is s, into the one before it,
// to its left or above.
func (c *coder) crosses(rs, dx, dy int) bool {
	if c.ctbX+dx < 0 || c.ctbY+dy < 0 {
		return false
	}
	near := rs + dx + dy*c.wide
	return (c.s.acrossSlices || c.address[near] == int32(c.s.address)) && (c.s.acrossTiles || c.s.tile[near] == c.s.tile[rs])
}

func (c *coder) readSAO(rs int) {
	if c.hasLeft && c.Bin(atSAOMerge) != 0 {
		c.saos[rs] = c.saos[rs-1]
		return
	}
	if c.hasUp && c.Bin(atSAOMerge) != 0 {
		c.saos[rs] = c.saos[rs-c.wide]
		return
	}
	for plane := range 3 {
		if plane > 0 && !c.s.saoColor || plane == 0 && !c.s.saoLuma {
			continue
		}
		o := &c.saos[rs][plane]
		if plane == 2 {
			o.kind, o.class = c.saos[rs][1].kind, c.saos[rs][1].class
		} else if c.Bin(atSAOType) != 0 {
			o.kind = 1 + uint8(c.Bypass())
		}
		if o.kind == 0 {
			continue
		}
		most := int16(1)<<(min(c.depth[plane], 10)-5) - 1
		for i := range 4 {
			for o.offsets[i] < most && c.Bypass() != 0 {
				o.offsets[i]++
			}
		}
		if o.kind == 1 {
			for i := range 4 {
				if o.offsets[i] != 0 && c.Bypass() != 0 {
					o.offsets[i] = -o.offsets[i]
				}
			}
			o.class = uint8(c.Bits(5))
		} else {
			o.offsets[2], o.offsets[3] = -o.offsets[2], -o.offsets[3]
			if plane < 2 {
				o.class = uint8(c.Bits(2))
			}
		}
		for i := range 4 {
			o.offsets[i] <<= c.s.saoShift[plane]
		}
	}
}

// spread4 puts zeros between the bits of a number below 16.
var spread4 = [16]uint8{0, 1, 4, 5, 16, 17, 20, 21, 64, 65, 68, 69, 80, 81, 84, 85}

// available is whether the block at xn, yn comes before the one at x, y, in the same slice
// and tile (6.4.1). x and y are in the current CTB.
func (c *coder) available(x, y, xn, yn int) bool {
	if xn < 0 || yn < 0 || xn >= c.width || yn >= c.height {
		return false
	}
	dx, dy := xn>>c.logCTB-c.ctbX, yn>>c.logCTB-c.ctbY
	if dx|dy == 0 {
		z := spread4[xn>>2&15] | spread4[yn>>2&15]<<1
		return z <= spread4[x>>2&15]|spread4[y>>2&15]<<1
	}
	switch {
	case dy == 0:
		return dx == -1 && c.hasLeft
	case dy != -1:
		return false
	case dx == 0:
		return c.hasUp
	case dx == -1:
		return c.hasUpLeft
	}
	return dx == 1 && c.hasUpRight
}

// fill puts a value at every 4x4 block of a rectangle, whose sides are given in samples.
func fill[T any](c *coder, to []T, x, y, w, h int, v T) {
	w >>= 2
	at := y>>2*c.across4 + x>>2
	for range h >> 2 {
		row := to[at:][:w]
		for i := range row {
			row[i] = v
		}
		at += c.across4
	}
}

// tree is coding_quadtree (7.3.8.4).
func (c *coder) tree(x, y, log, depth int) error {
	size := 1 << log
	split := log > c.logCB
	if x+size <= c.width && y+size <= c.height && split {
		context := atSplit
		at := y>>2*c.across4 + x>>2
		if (x&(1<<c.logCTB-1) != 0 || c.hasLeft) && int(c.depths[at-1]) > depth {
			context++
		}
		if (y&(1<<c.logCTB-1) != 0 || c.hasUp) && int(c.depths[at-c.across4]) > depth {
			context++
		}
		split = c.Bin(context) != 0
	}
	if c.s.deltaQP && log >= c.s.logQG {
		c.deltaRead, c.deltaQP = false, 0
	}
	if log >= c.s.logQG {
		c.startGroup(x, y)
	}
	if !split {
		return c.codingUnit(x, y, log, depth)
	}
	half := size / 2
	for i := range 4 {
		x, y := x+i&1*half, y+i>>1*half
		if x < c.width && y < c.height {
			if err := c.tree(x, y, log-1, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// startGroup predicts the quantizer of a quantization group (8.6.1).
func (c *coder) startGroup(x, y int) {
	inside := 1<<c.logCTB - 1
	left, up := c.lastQP, c.lastQP
	at := y>>2*c.across4 + x>>2
	if x&inside != 0 {
		left = int(c.qps[at-1])
	}
	if y&inside != 0 {
		up = int(c.qps[at-c.across4])
	}
	c.predictedQP = (left + up + 1) >> 1
	c.setQP()
}

func (c *coder) setQP() {
	offset := (c.depth[0] - 8) * 6
	span := 52 + offset
	c.qp = ((c.predictedQP+c.deltaQP+offset)%span+span)%span - offset
	c.planeQP[0] = c.qp + offset
	if c.chroma != 0 {
		offset := (c.depth[1] - 8) * 6
		for plane := 1; plane < 3; plane++ {
			c.planeQP[plane] = chromaQP(c.chroma, min(max(c.qp+c.s.chromaQP[plane], -offset), 57)) + offset
		}
	}
}

func (c *coder) readDeltaQP() {
	if !c.s.deltaQP || c.deltaRead {
		return
	}
	c.deltaRead = true
	v := 0
	for v < 5 && c.Bin(atDeltaQP+min(v, 1)) != 0 {
		v++
	}
	if v == 5 {
		v += c.golomb(0)
	}
	if v != 0 && c.Bypass() != 0 {
		v = -v
	}
	c.deltaQP = v
	c.setQP()
}

// golomb reads an Exp-Golomb number of order k (9.3.3.5).
func (c *coder) golomb(k int) int {
	v := 0
	for c.Bypass() != 0 && k < 24 {
		v += 1 << k
		k++
	}
	return v + int(c.Bits(k))
}

// codingUnit is 7.3.8.5.
func (c *coder) codingUnit(x, y, log, depth int) error {
	size := 1 << log
	u := &c.unit
	*u = unit{x: x, y: y, log: log}
	at := y>>2*c.across4 + x>>2
	hasLeft, hasUp := x&(1<<c.logCTB-1) != 0 || c.hasLeft, y&(1<<c.logCTB-1) != 0 || c.hasUp
	info := uint8(0)
	if c.s.bypass && c.Bin(atBypass) != 0 {
		u.bypass = true
		info |= isUnfiltered
	}
	c.outline(x, y, size)
	fill(c, c.depths, x, y, size, size, uint8(depth))
	if c.s.kind != sliceI {
		context := atSkip
		if hasLeft && c.info[at-1]&isSkipped != 0 {
			context++
		}
		if hasUp && c.info[at-c.across4]&isSkipped != 0 {
			context++
		}
		if c.Bin(context) != 0 {
			fill(c, c.info, x, y, size, size, info|isSkipped)
			fill(c, c.modes, x, y, size, size, 1)
			c.mergeUnit(x, y, size, size, 0)
			c.finishUnit(size)
			return nil
		}
		u.intra = c.Bin(atPredMode) != 0
	} else {
		u.intra = true
	}
	if !u.intra || log == c.logCB {
		u.part = c.readPart(log)
	}
	if u.intra {
		info |= isIntra
		fill(c, c.motions, x, y, size, size, still)
		if u.part == part2Nx2N && c.pcm && log >= c.logPCM && log <= c.logMaxPCM && c.End() {
			if c.pcmUnfiltered {
				info |= isUnfiltered
			}
			fill(c, c.info, x, y, size, size, info)
			fill(c, c.modes, x, y, size, size, 1)
			c.finishUnit(size)
			return c.samples(x, y, log)
		}
		fill(c, c.info, x, y, size, size, info)
		c.readModes(x, y, size)
		u.maxDepth = c.depthIntra + one(u.part == partNxN)
	} else {
		fill(c, c.info, x, y, size, size, info)
		fill(c, c.modes, x, y, size, size, 1)
		whole := false
		half, quarter := size/2, size/4
		switch u.part {
		case part2Nx2N:
			whole = c.predictionUnit(x, y, size, size, 0)
		case part2NxN:
			c.predictionUnit(x, y, size, half, 0)
			c.predictionUnit(x, y+half, size, half, 1)
		case partNx2N:
			c.predictionUnit(x, y, half, size, 0)
			c.predictionUnit(x+half, y, half, size, 1)
		case part2NxnU:
			c.predictionUnit(x, y, size, quarter, 0)
			c.predictionUnit(x, y+quarter, size, size-quarter, 1)
		case part2NxnD:
			c.predictionUnit(x, y, size, size-quarter, 0)
			c.predictionUnit(x, y+size-quarter, size, quarter, 1)
		case partnLx2N:
			c.predictionUnit(x, y, quarter, size, 0)
			c.predictionUnit(x+quarter, y, size-quarter, size, 1)
		case partnRx2N:
			c.predictionUnit(x, y, size-quarter, size, 0)
			c.predictionUnit(x+size-quarter, y, quarter, size, 1)
		case partNxN:
			for i := range 4 {
				c.predictionUnit(x+i&1*half, y+i>>1*half, half, half, i)
			}
		}
		u.maxDepth = c.depthInter
		if !whole && c.Bin(atRootCoded) == 0 {
			c.finishUnit(size)
			return nil
		}
	}
	c.transformTree(x, y, x, y, log, 0, 0, 0, 0)
	c.finishUnit(size)
	return nil
}

func (c *coder) finishUnit(size int) {
	fill(c, c.qps, c.unit.x, c.unit.y, size, size, int8(c.qp))
	c.lastQP = c.qp
}

// outline marks a coding unit's left and top edges for the deblocking filter.
func (c *coder) outline(x, y, size int) {
	if c.s.unfiltered {
		return
	}
	inside := 1<<c.logCTB - 1
	if x&inside != 0 || c.left0 {
		c.markLeft(x, y, size, leftTransform)
	}
	if y&inside != 0 || c.up0 {
		c.markTop(x, y, size, topTransform)
	}
}

func (c *coder) markLeft(x, y, size int, edge uint8) {
	if x&7 != 0 || c.s.unfiltered {
		return
	}
	at := y>>2*c.across4 + x>>2
	for range size >> 2 {
		c.edges[at] |= edge
		at += c.across4
	}
}

func (c *coder) markTop(x, y, size int, edge uint8) {
	if y&7 != 0 || c.s.unfiltered {
		return
	}
	row := c.edges[y>>2*c.across4+x>>2:][:size>>2]
	for i := range row {
		row[i] |= edge
	}
}

func (c *coder) readPart(log int) int {
	if c.Bin(atPartMode) != 0 {
		return part2Nx2N
	}
	if c.unit.intra {
		return partNxN
	}
	if log == c.logCB {
		if c.Bin(atPartMode+1) != 0 {
			return part2NxN
		}
		if log == 3 || c.Bin(atPartMode+2) != 0 {
			return partNx2N
		}
		return partNxN
	}
	rows := c.Bin(atPartMode+1) != 0
	if !c.asymmetric || c.Bin(atPartMode+3) != 0 {
		if rows {
			return part2NxN
		}
		return partNx2N
	}
	second := int(c.Bypass())
	if rows {
		return part2NxnU + second
	}
	return partnLx2N + second
}

// samples reads a coding unit that has its samples as they are (7.3.8.7).
func (c *coder) samples(x, y, log int) error {
	r := bitstream.Reader{Data: c.Data(), At: c.Raw() * 8}
	for plane := range 3 {
		if plane > 0 && c.chroma == 0 {
			break
		}
		w, h, px, py := 1<<log, 1<<log, x, y
		if plane > 0 {
			w, h, px, py = w>>c.subX, h>>c.subY, x>>c.subX, y>>c.subY
		}
		bits := c.pcmDepth[plane]
		for j := range h {
			row := c.p.planes[plane][(py+j)*c.p.strides[plane]+px:][:w]
			for i := range row {
				row[i] = uint16(r.U(bits) << (c.depth[plane] - bits))
			}
		}
	}
	if r.Over() {
		return damaged("slice data")
	}
	c.Restart(c.Data(), (r.At+7)>>3)
	return nil
}

// readModes reads the intra prediction modes of a coding unit (8.4.2 and 8.4.3).
func (c *coder) readModes(x, y, size int) {
	u := &c.unit
	n, part := 1, size
	if u.part == partNxN {
		n, part = 4, size/2
	}
	var known [4]bool
	for i := range n {
		known[i] = c.Bin(atPrevIntra) != 0
	}
	for i := range n {
		x, y := x+i&1*part, y+i>>1*part
		at := y>>2*c.across4 + x>>2
		left, up := uint8(1), uint8(1)
		if c.available(x, y, x-1, y) {
			left = c.modes[at-1]
		}
		if y&(1<<c.logCTB-1) != 0 && c.available(x, y, x, y-1) {
			up = c.modes[at-c.across4]
		}
		var likely [3]uint8
		switch {
		case left != up:
			likely = [3]uint8{left, up, 26}
			if left != 0 && up != 0 {
				likely[2] = 0
			} else if left != 1 && up != 1 {
				likely[2] = 1
			}
		case left < 2:
			likely = [3]uint8{0, 1, 26}
		default:
			likely = [3]uint8{left, 2 + (left+29)&31, 2 + (left-2+1)&31}
		}
		mode := uint8(0)
		if known[i] {
			k := 0
			for k < 2 && c.Bypass() != 0 {
				k++
			}
			mode = likely[k]
		} else {
			mode = uint8(c.Bits(5))
			a, b, d := likely[0], likely[1], likely[2]
			if a > b {
				a, b = b, a
			}
			if a > d {
				a, d = d, a
			}
			if b > d {
				b, d = d, b
			}
			for _, v := range [3]uint8{a, b, d} {
				if mode >= v {
					mode++
				}
			}
		}
		u.luma[i] = mode
		fill(c, c.modes, x, y, part, part, mode)
	}
	if c.chroma == 0 {
		return
	}
	if c.chroma != 3 {
		n = 1
	}
	for i := range n {
		mode := u.luma[i]
		if c.Bin(atChromaMode) != 0 {
			fixed := [4]uint8{0, 26, 10, 1}[c.Bits(2)]
			if fixed == mode {
				fixed = 34
			}
			mode = fixed
		}
		if c.chroma == 2 {
			mode = modes422[mode]
		}
		u.color[i] = mode
	}
	for i := n; i < 4; i++ {
		u.color[i] = u.color[0]
	}
	if u.part != partNxN {
		for i := 1; i < 4; i++ {
			u.luma[i] = u.luma[0]
		}
	}
}

// transformTree is 7.3.8.8. cb and cr have a bit for each chroma block that has
// coefficients: one, or for 4:2:2 two.
func (c *coder) transformTree(x, y, baseX, baseY, log, depth, index int, cb, cr uint32) {
	u := &c.unit
	split := log > c.logMaxTB || depth == 0 && (u.part == partNxN && u.intra || c.depthInter == 0 && !u.intra && u.part != part2Nx2N)
	if log <= c.logMaxTB && log > c.logTB && depth < u.maxDepth && !(u.intra && u.part == partNxN && depth == 0) {
		split = c.Bin(atSplitTB+5-log) != 0
	} else if log <= c.logTB {
		split = false
	}
	if log > 2 && c.chroma != 0 || c.chroma == 3 {
		two := c.chroma == 2 && (!split || log == 3)
		for _, coded := range [2]*uint32{&cb, &cr} {
			if depth == 0 || *coded != 0 {
				*coded = c.Bin(atCodedChroma + depth)
				if two {
					*coded |= c.Bin(atCodedChroma+depth) << 1
				}
			}
		}
	}
	if split {
		half := 1 << (log - 1)
		for i := range 4 {
			c.transformTree(x+i&1*half, y+i>>1*half, x, y, log-1, depth+1, i, cb, cr)
		}
		return
	}
	luma := true
	if u.intra || depth != 0 || cb|cr != 0 {
		luma = c.Bin(atCodedLuma+one(depth == 0)) != 0
	}
	c.transformUnit(x, y, baseX, baseY, log, depth, index, luma, cb, cr)
}

// transformUnit is 7.3.8.10, and predicts intra blocks on the way (8.4.4.1).
func (c *coder) transformUnit(x, y, baseX, baseY, log, depth, index int, luma bool, cb, cr uint32) {
	u := &c.unit
	size := 1 << log
	if depth > 0 {
		if x != u.x {
			c.markLeft(x, y, size, leftTransform)
		}
		if y != u.y {
			c.markTop(x, y, size, topTransform)
		}
	}
	if luma || cb|cr != 0 {
		c.readDeltaQP()
	}
	mode := 0
	part := 0
	if u.intra {
		if u.part == partNxN {
			part = one(x >= u.x+1<<(u.log-1)) + 2*one(y >= u.y+1<<(u.log-1))
		}
		mode = int(u.luma[part])
		c.predictIntra(0, x, y, log, mode)
	}
	if luma {
		at := y>>2*c.across4 + x>>2
		for range size >> 2 {
			row := c.info[at:][:size>>2]
			for i := range row {
				row[i] |= isCoded
			}
			at += c.across4
		}
		c.residual(0, x, y, log, mode)
	}
	if c.chroma == 0 {
		return
	}
	if log == 2 && c.chroma != 3 {
		if index != 3 {
			return
		}
		x, y = baseX, baseY
		part = 0
	} else {
		log -= c.subX
	}
	blocks := 1 + one(c.chroma == 2)
	x, y = x>>c.subX, y>>c.subY
	mode = int(u.color[part])
	for plane, coded := range [2]uint32{cb, cr} {
		for i := range blocks {
			y := y + i<<log
			if u.intra {
				c.predictIntra(plane+1, x, y, log, mode)
			}
			if coded>>i&1 != 0 {
				c.residual(plane+1, x, y, log, mode)
			}
		}
	}
}
