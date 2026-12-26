package vp9

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// Block sizes, as the tables count them. Those below square8 are parts of an 8x8 block.
const (
	square8  = 3
	square16 = 6
	square64 = 12
	invalid  = 13
)

// Ways to predict a block; those before nearest are from its surroundings.
const (
	modeDC = iota
	modeV
	modeH
	mode45
	mode135
	mode117
	mode153
	mode207
	mode63
	modeTM
	nearest
	near
	zero
	fresh
)

var (
	// A block's sides in units of 8 and 4 samples, and the second's logarithms.
	wide8  = [13]int{1, 1, 1, 1, 1, 2, 2, 2, 4, 4, 4, 8, 8}
	high8  = [13]int{1, 1, 1, 1, 2, 1, 2, 4, 2, 4, 8, 4, 8}
	wide4  = [14]int{1, 1, 2, 2, 2, 4, 4, 4, 8, 8, 8, 16, 16}
	high4  = [14]int{1, 2, 1, 2, 4, 2, 4, 8, 4, 8, 16, 8, 16}
	logW   = [13]uint8{0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4}
	logH   = [13]uint8{0, 1, 0, 1, 2, 1, 2, 3, 2, 3, 4, 3, 4}
	groups = [13]uint8{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 3}
	// The largest transform that fits.
	fitting = [14]uint8{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 3}
)

// vector is a motion vector in eighths of a sample.
type vector struct{ y, x int16 }

// block is what later blocks, the loop filter and the next frame need of a block.
type block struct {
	size, mode, chroma uint8
	transform, filter  uint8
	segment            uint8
	skip, inter        bool
	ref                [2]int8  // the second is inside when there is one
	quarters           [4]uint8 // the modes of its 4x4 parts
	motion             [2][4]vector
}

// coder decodes one frame at a time.
type coder struct {
	h       *header
	b       bitstream.Boolean
	chances chances
	counts  counts
	sizes   int // how transform sizes are chosen: the largest, or selected
	pairs   int
	fixed   int8
	varied  [2]int8

	p             *picture
	refs          [4]*picture // by the names above
	columns, rows int         // in units of 8 samples
	parse         bool        // the frame is never seen: only read what later ones inherit
	bad           bool

	// grid has the block at each 8x8, taken from blocks; the last frame's are kept for its
	// motion.
	grid, lastGrid     []*block
	blocks, lastBlocks []block
	used               int
	blank              block
	inherit            bool // motion may come from the last frame

	map_, lastMap []uint8 // segments

	// What decisions depend on, of the blocks above and to the left.
	abovePartition, aboveSegment []uint8
	leftPartition, leftSegment   [8]uint8
	aboveCoded                   [3][]uint8
	leftCoded                    [3][16]uint8

	steps [8][2][2]int32 // by segment, luma or chroma, and first or later coefficient

	// The block being decoded.
	row, column  int
	first, end   int // the tile's columns
	above, left  *block
	cur          *block
	coefficients [32 * 32]int32
	turned       [32 * 32]int32
	energy       [32 * 32]uint8
	predicted    [2][64 * 64]uint16
	halves       [64 * (64*5 + 16)]uint16
	border       [(64*5 + 16) * (64*5 + 16)]uint16
	edge         [1 + 64 + 8]uint16
	side         [32]uint16
}

// ready sizes everything for a frame.
func (c *coder) ready(h *header, p *picture, changed bool) {
	c.h, c.p = h, p
	c.columns, c.rows = (h.width+7)>>3, (h.height+7)>>3
	n := c.columns * c.rows
	c.grid, c.lastGrid = c.lastGrid, c.grid
	c.blocks, c.lastBlocks = c.lastBlocks, c.blocks
	if len(c.blocks) != n {
		c.grid, c.blocks = make([]*block, n), make([]block, n)
	}
	c.used = 0
	for i := range c.grid {
		c.grid[i] = &c.blank
	}
	if changed || len(c.map_) != n {
		c.map_, c.lastMap = make([]uint8, n), make([]uint8, n)
	}
	if h.intra || h.resilient {
		clear(c.lastMap)
	}
	if edge := (c.columns + 7) &^ 7; len(c.abovePartition) != edge {
		c.abovePartition, c.aboveSegment = make([]uint8, edge), make([]uint8, edge)
		for i := range c.aboveCoded {
			c.aboveCoded[i] = make([]uint8, 2*edge)
		}
	}
	for i := range c.steps {
		q := h.base
		if h.has(uint8(i), useQuantizer) {
			q = h.data[i][useQuantizer]
			if !h.absolute {
				q += h.base
			}
			q = min(max(q, 0), 255)
		}
		deep := (h.depth - 8) >> 1
		at := func(plus int) int { return min(max(q+plus, 0), 255) }
		c.steps[i] = [2][2]int32{
			{dcSteps[deep][at(h.plus[0])], acSteps[deep][q]},
			{dcSteps[deep][at(h.plus[1])], acSteps[deep][at(h.plus[2])]},
		}
	}
}

// tiles decodes the frame's blocks (6.4).
func (c *coder) tiles(data []byte) error {
	h := c.h
	offset := func(i, size, log int) int {
		return min(i*((size+7)>>3)>>log<<3, size)
	}
	clear(c.abovePartition)
	clear(c.aboveSegment)
	for i := range c.aboveCoded {
		clear(c.aboveCoded[i])
	}
	for r := range 1 << h.rows {
		for t := range 1 << h.columns {
			tile := data
			if r != 1<<h.rows-1 || t != 1<<h.columns-1 {
				if len(data) < 4 {
					return damaged("tile")
				}
				size := int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
				if size > len(data)-4 {
					return damaged("tile")
				}
				tile, data = data[4:4+size], data[4+size:]
			}
			if c.b.Start(tile); len(tile) == 0 || c.b.Read(128) != 0 {
				return damaged("tile")
			}
			c.first, c.end = offset(t, c.columns, h.columns), offset(t+1, c.columns, h.columns)
			for row := offset(r, c.rows, h.rows); row < offset(r+1, c.rows, h.rows); row += 8 {
				c.leftPartition, c.leftSegment = [8]uint8{}, [8]uint8{}
				c.leftCoded = [3][16]uint8{}
				for column := c.first; column < c.end; column += 8 {
					c.divide(row, column, square64, 3)
					if c.bad {
						return damaged("block")
					}
				}
			}
		}
	}
	return nil
}

// divide decodes a square of blocks (6.4.3). Its side is 8 samples shifted left by log.
func (c *coder) divide(row, column int, size uint8, log int) {
	if row >= c.rows || column >= c.columns {
		return
	}
	side := 1 << log
	half := side >> 1
	below, beside := row+half < c.rows, column+half < c.columns
	above, left := c.abovePartition[column:][:side], c.leftPartition[row&7:][:side]
	var a, l uint8
	for i := range above {
		a |= above[i]
		l |= left[i]
	}
	// The split at each size sets its own bit.
	bit := uint8(8) >> log
	ctx := log*4 + boolToInt(l&bit != 0)*2 + boolToInt(a&bit != 0)
	p := &c.chances.partition[ctx]
	if c.h.intra {
		p = &keyPartition[ctx]
	}
	var way int
	switch {
	case below && beside:
		way = c.b.Tree(partitionTree, p[:])
	case beside:
		way = 1 + 2*c.b.Read(p[1])
	case below:
		way = 2 + c.b.Read(p[2])
	default:
		way = 3
	}
	c.counts.partition[ctx][way]++
	part := subsizes[way][size]
	switch {
	case part < square8 || way == 0:
		c.block(row, column, part)
	case way == 1:
		c.block(row, column, part)
		if below {
			c.block(row+half, column, part)
		}
	case way == 2:
		c.block(row, column, part)
		if beside {
			c.block(row, column+half, part)
		}
	default:
		c.divide(row, column, part, log-1)
		c.divide(row, column+half, part, log-1)
		c.divide(row+half, column, part, log-1)
		c.divide(row+half, column+half, part, log-1)
	}
	if size == square8 || way != 3 {
		a, l := 15>>logW[part], 15>>logH[part]
		for i := range above {
			above[i], left[i] = uint8(a), uint8(l)
		}
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (c *coder) block(row, column int, size uint8) {
	if c.bad {
		return
	}
	b := &c.blocks[c.used]
	c.used++
	*b = block{size: size}
	c.cur, c.row, c.column = b, row, column
	c.above, c.left = nil, nil
	if row > 0 {
		c.above = c.grid[(row-1)*c.columns+column]
	}
	if column > c.first {
		c.left = c.grid[row*c.columns+column-1]
	}
	if c.h.intra {
		c.keyModes(b)
	} else {
		c.modes(b)
	}
	if coded := c.residual(b); b.inter && size >= square8 && !coded {
		b.skip = true
	}
	w, h := min(wide8[size], c.columns-column), min(high8[size], c.rows-row)
	for y := range h {
		cells := c.grid[(row+y)*c.columns+column:][:w]
		for x := range cells {
			cells[x] = b
		}
	}
}

// keyModes reads how a block of a frame without references is predicted (6.4.6).
func (c *coder) keyModes(b *block) {
	if c.h.enabled {
		if c.h.update {
			b.segment = uint8(c.b.Tree(segmentTree, c.h.tree[:]))
			c.setSegment(b)
		} else {
			c.keepSegment(b)
		}
	}
	c.readSkip(b)
	c.readSize(b, true)
	mode := func(quarter int) uint8 {
		above, left := uint8(modeDC), uint8(modeDC)
		if quarter >= 2 {
			above = b.quarters[quarter-2]
		} else if c.above != nil {
			above = c.above.quarters[quarter+2]
		}
		if quarter&1 != 0 {
			left = b.quarters[quarter-1]
		} else if c.left != nil {
			left = c.left.quarters[quarter+1]
		}
		return uint8(c.b.Tree(modeTree, keyMode[above][left][:]))
	}
	c.readQuarters(b, mode)
	b.chroma = uint8(c.b.Tree(modeTree, keyChroma[b.mode][:]))
}

// readQuarters reads a mode for the block, or for each of its parts smaller than 8x8.
func (c *coder) readQuarters(b *block, mode func(quarter int) uint8) {
	switch b.size {
	case 0:
		for i := range b.quarters {
			b.quarters[i] = mode(i)
		}
	case 1: // two side by side
		for i := range 2 {
			b.quarters[i] = mode(i)
			b.quarters[i+2] = b.quarters[i]
		}
	case 2:
		for i := 0; i < 4; i += 2 {
			b.quarters[i] = mode(i)
			b.quarters[i+1] = b.quarters[i]
		}
	default:
		m := mode(0)
		b.quarters = [4]uint8{m, m, m, m}
	}
	b.mode = b.quarters[3]
}

func (c *coder) readSkip(b *block) {
	if c.h.has(b.segment, useSkip) {
		b.skip = true
		return
	}
	ctx := 0
	if c.above != nil && c.above.skip {
		ctx++
	}
	if c.left != nil && c.left.skip {
		ctx++
	}
	bit := c.b.Read(c.chances.skip[ctx])
	c.counts.skip[ctx][bit]++
	b.skip = bit != 0
}

func (c *coder) readSize(b *block, choose bool) {
	most := fitting[b.size]
	if !choose || c.sizes != selected || b.size < square8 {
		b.transform = min(most, uint8(min(c.sizes, largest)))
		return
	}
	above, left := most, most
	if c.above != nil && !c.above.skip {
		above = c.above.transform
	}
	if c.left != nil && !c.left.skip {
		left = c.left.transform
	}
	if c.left == nil {
		left = above
	}
	if c.above == nil {
		above = left
	}
	ctx := boolToInt(above+left > most)
	size := c.b.Tree(sizeTree[most], c.chances.size[most][ctx][:])
	c.counts.size[most][ctx][size]++
	b.transform = uint8(size)
}

// cells calls fn with each row of the segment maps under the block.
func (c *coder) cells(b *block, fn func(now, before []uint8)) {
	w := min(wide8[b.size], c.columns-c.column)
	for y := range min(high8[b.size], c.rows-c.row) {
		at := (c.row+y)*c.columns + c.column
		fn(c.map_[at:][:w], c.lastMap[at:][:w])
	}
}

func (c *coder) setSegment(b *block) {
	c.cells(b, func(now, _ []uint8) {
		for i := range now {
			now[i] = b.segment
		}
	})
}

func (c *coder) keepSegment(b *block) {
	c.cells(b, func(now, before []uint8) { copy(now, before) })
}

func (c *coder) readSegment(b *block) {
	h := c.h
	if !h.enabled {
		return
	}
	expected := uint8(7)
	c.cells(b, func(_, before []uint8) {
		for _, s := range before {
			expected = min(expected, s)
		}
	})
	if !h.update {
		b.segment = expected
		c.keepSegment(b)
		return
	}
	if h.temporal {
		above, left := c.aboveSegment[c.column:], c.leftSegment[c.row&7:]
		as := c.b.Read(h.predicted[above[0]+left[0]])
		for i := range min(wide8[b.size], len(above)) {
			above[i] = uint8(as)
		}
		for i := range high8[b.size] {
			left[i] = uint8(as)
		}
		if as != 0 {
			b.segment = expected
			c.setSegment(b)
			return
		}
	}
	b.segment = uint8(c.b.Tree(segmentTree, h.tree[:]))
	c.setSegment(b)
}

// modes reads how a block of any other frame is predicted (6.4.11).
func (c *coder) modes(b *block) {
	c.readSegment(b)
	c.readSkip(b)
	if c.h.has(b.segment, useReference) {
		b.inter = c.h.data[b.segment][useReference] != inside
	} else {
		ctx := 0
		aboveIntra, leftIntra := c.above != nil && !c.above.inter, c.left != nil && !c.left.inter
		switch {
		case c.above != nil && c.left != nil:
			ctx = boolToInt(aboveIntra || leftIntra)
			if aboveIntra && leftIntra {
				ctx = 3
			}
		case aboveIntra || leftIntra:
			ctx = 2
		}
		bit := c.b.Read(c.chances.inter[ctx])
		c.counts.inter[ctx][bit]++
		b.inter = bit != 0
	}
	c.readSize(b, !b.skip || !b.inter)
	if b.inter {
		c.motionModes(b)
		return
	}
	group := groups[b.size] // zero for the small ones
	c.readQuarters(b, func(int) uint8 {
		m := c.b.Tree(modeTree, c.chances.mode[group][:])
		c.counts.mode[group][m]++
		return uint8(m)
	})
	m := c.b.Tree(modeTree, c.chances.chroma[b.mode][:])
	c.counts.chroma[b.mode][m]++
	b.chroma = uint8(m)
}

// frame decodes a frame's compressed header and blocks.
func (c *coder) frame(header, tiles []byte) error {
	c.counts, c.bad = counts{}, false
	if c.b.Start(header); c.b.Read(128) != 0 {
		return damaged("compressed header")
	}
	c.changes()
	return c.tiles(tiles)
}
