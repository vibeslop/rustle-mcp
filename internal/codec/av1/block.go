package av1

import "slices"

const (
	motionSimple = 0
	motionObmc   = 1
	motionWarp   = 2
)

// vector is a motion vector in eighths of a sample.
type vector struct{ y, x int16 }

// block is what later blocks, the filters and later frames ask of a decoded one. All its
// 4x4 units share it.
type block struct {
	row, col       int32 // in units of 4x4 luma samples, as all rows and columns here
	mvs            [2]vector
	refs           [2]int8 // noFrame for the second of one
	deltaLF        [4]int8
	filters        [2]uint8 // vertical and horizontal
	size           uint8
	mode, uvMode   uint8
	segment        uint8
	groupIdx, idx  uint8 // comp_group_idx and compound_idx
	inter, intrabc bool
	skip, skipMode bool
	paletteSize    [2]uint8
	palette        [3][8]uint16
}

func (b *block) single() bool { return b.refs[1] <= intraFrame }
func (b *block) intra() bool  { return b.refs[0] <= intraFrame }

// tile decodes one tile at a time, on its own goroutine.
type tile struct {
	*job
	coder
	rowStart, rowEnd, colStart, colEnd int

	slab []*[256]block // blocks of this frame's tiles
	used int

	// What the blocks above and to the left left behind, for contexts.
	aboveLevel, aboveDc [3][]uint8
	leftLevel, leftDc   [3][]uint8
	aboveSeg, leftSeg   []uint8

	decoded [3][34]uint64 // which 4x4 blocks of the superblock are done, from -1, -1

	quant      int // CurrentQIndex
	readDeltas bool
	deltaLF    [4]int8
	wienerRef  [3][2][3]int8
	sgrRef     [3][2]int8

	// The block being decoded.
	*block
	above, left             *block
	w4, h4                  int
	chroma                  bool
	aboveChroma, leftChroma bool
	lossless                bool
	angleY, angleUV         int
	cfl                     [3]int
	filterMode              int // of filter intra, or -1
	txSize                  int
	lumaW, lumaH            int
	motion                  int
	interintra              int // the mode, or -1
	wedge                   bool
	wedgeIndex, wedgeSign   int
	compoundKind            int
	maskInverse             bool
	colors                  [2][64 * 64]uint8
	order                   [8]uint8

	vectors
	coefficients
	predictor
}

func (t *tile) active(feature int) bool {
	return t.h.segments && t.h.featuresOn[t.segment][feature]
}

func (t *tile) inside(row, col int) bool {
	return col >= t.colStart && col < t.colEnd && row >= t.rowStart && row < t.rowEnd
}

// at is the block there, or nil outside the tile or where none is decoded yet.
func (t *tile) at(row, col int) *block {
	if !t.inside(row, col) {
		return nil
	}
	return t.grid[row*t.h.miCols+col]
}

// decode decodes the tile (5.11.2).
func (t *tile) decode(data []byte, row, col int) {
	h := t.h
	t.rowStart, t.rowEnd = h.rowStarts[row], h.rowStarts[row+1]
	t.colStart, t.colEnd = h.colStarts[col], h.colStarts[col+1]
	t.cdfs, t.frozen, t.quant = t.starting, h.noUpdate, h.quant
	t.start(data)
	t.deltaLF = [4]int8{}
	size, step := block64x64, 16
	if t.seq.super128 {
		size, step = block128x128, 32
	}
	for p := range 3 {
		clear(t.aboveLevel[p])
		clear(t.aboveDc[p])
		for pass := range 2 {
			t.wienerRef[p][pass] = [3]int8{3, -7, 15}
		}
		t.sgrRef[p] = [2]int8{-32, 31}
	}
	clear(t.aboveSeg)
	for r := t.rowStart; r < t.rowEnd; r += step {
		for p := range 3 {
			clear(t.leftLevel[p])
			clear(t.leftDc[p])
		}
		clear(t.leftSeg)
		for c := t.colStart; c < t.colEnd; c += step {
			t.readDeltas = h.deltaQ
			t.clearDecoded(r, c, step)
			if !h.intrabc {
				t.restoration(r, c, step)
			}
			t.partition(r, c, size)
			if t.over > 16 {
				return // the data ended long ago
			}
		}
	}
}

func (t *tile) clearDecoded(r, c, step int) {
	for p := range t.seq.count {
		subX, subY := t.sub(p)
		wide, high := (t.colEnd-c)>>subX, (t.rowEnd-r)>>subY
		d := &t.decoded[p]
		d[0] = 1<<(min(step>>subX, wide-1)+2) - 1
		for y := range step>>subY + 1 {
			d[y+1] = 0
			if y < high && y < step>>subY {
				d[y+1] = 1
			}
		}
	}
}

func (t *tile) partition(r, c, size int) {
	if r >= t.h.miRows || c >= t.h.miCols {
		return
	}
	half := int(blockWide4[size]) >> 1
	quarter := half >> 1
	rows, cols := r+half < t.h.miRows, c+half < t.h.miCols
	kind := partitionSplit
	if size < block8x8 {
		kind = partitionNone
	} else if rows || cols {
		log := miWidthLog2[size]
		context := 0
		if b := t.at(r-1, c); b != nil && miWidthLog2[b.size] < log {
			context = 1
		}
		if b := t.at(r, c-1); b != nil && miHeightLog2[b.size] < log {
			context += 2
		}
		at := partitionCdf + (int(log-1)*4+context)*11
		n := 10
		if size == block8x8 {
			n = 4
		} else if size == block128x128 {
			n = 8
		}
		p := t.cdfs[at : at+11]
		odds := func(kinds ...int) (sum uint32) {
			for _, k := range kinds {
				if k < n {
					sum += uint32(p[k-1] - p[k])
				}
			}
			return sum
		}
		switch {
		case rows && cols:
			kind = t.symbol(at, n)
		case cols:
			if !t.evenly(odds(partitionVert, partitionSplit, partitionHorzA, partitionVertA, partitionVertB, partitionVert4)) {
				kind = partitionHorz
			}
		default:
			if !t.evenly(odds(partitionHorz, partitionSplit, partitionHorzA, partitionHorzB, partitionVertA, partitionHorz4)) {
				kind = partitionVert
			}
		}
	}
	part, small := int(partitionSubsize[kind][size]), int(partitionSubsize[partitionSplit][size])
	if part > block64x16 {
		panic("partition of a size there is none of")
	}
	switch kind {
	case partitionNone:
		t.one(r, c, part)
	case partitionHorz:
		t.one(r, c, part)
		if rows {
			t.one(r+half, c, part)
		}
	case partitionVert:
		t.one(r, c, part)
		if cols {
			t.one(r, c+half, part)
		}
	case partitionSplit:
		t.partition(r, c, part)
		t.partition(r, c+half, part)
		t.partition(r+half, c, part)
		t.partition(r+half, c+half, part)
	case partitionHorzA:
		t.one(r, c, small)
		t.one(r, c+half, small)
		t.one(r+half, c, part)
	case partitionHorzB:
		t.one(r, c, part)
		t.one(r+half, c, small)
		t.one(r+half, c+half, small)
	case partitionVertA:
		t.one(r, c, small)
		t.one(r+half, c, small)
		t.one(r, c+half, part)
	case partitionVertB:
		t.one(r, c, part)
		t.one(r, c+half, small)
		t.one(r+half, c+half, small)
	case partitionHorz4:
		for i := range 4 {
			if i < 3 || r+quarter*3 < t.h.miRows {
				t.one(r+quarter*i, c, part)
			}
		}
	case partitionVert4:
		for i := range 4 {
			if i < 3 || c+quarter*3 < t.h.miCols {
				t.one(r, c+quarter*i, part)
			}
		}
	}
}

// next is a cleared block of the tile's own.
func (t *tile) next() *block {
	if t.used == len(t.slab)*256 {
		t.slab = append(t.slab, new([256]block))
	}
	b := &t.slab[t.used>>8][t.used&255]
	t.used++
	*b = block{}
	return b
}

// one decodes a block (5.11.5).
func (t *tile) one(r, c, size int) {
	t.block = t.next()
	t.row, t.col, t.size = int32(r), int32(c), uint8(size)
	t.w4, t.h4 = int(blockWide4[size]), int(blockHigh4[size])
	subX, subY := t.seq.subX, t.seq.subY
	t.chroma = t.seq.count > 1 && !(t.h4 == 1 && subY == 1 && r&1 == 0) && !(t.w4 == 1 && subX == 1 && c&1 == 0)
	t.above, t.left = t.at(r-1, c), t.at(r, c-1)
	t.aboveChroma, t.leftChroma = t.above != nil, t.left != nil
	if subY == 1 && t.h4 == 1 {
		t.aboveChroma = t.inside(r-2, c)
	}
	if subX == 1 && t.w4 == 1 {
		t.leftChroma = t.inside(r, c-2)
	}
	t.filterMode, t.interintra, t.motion, t.compoundKind = -1, -1, motionSimple, compoundAverage
	t.idx, t.angleY, t.angleUV = 1, 0, 0
	t.refs = [2]int8{intraFrame, noFrame}
	if t.h.intra {
		t.intraFrameInfo()
	} else {
		t.interFrameInfo()
	}
	t.paletteTokens()
	t.blockTxSize()
	if t.skip {
		t.resetContexts()
	}
	t.block.deltaLF = t.deltaLF
	rows, cols := min(t.h4, t.h.miRows-r), min(t.w4, t.h.miCols-c)
	for y := range rows {
		line := t.grid[(r+y)*t.h.miCols+c:][:cols]
		for i := range line {
			line[i] = t.block
		}
	}
	if t.h.segments {
		for y := range rows {
			line := t.cur.segments[(r+y)*t.h.miCols+c:][:cols]
			for i := range line {
				line[i] = t.segment
			}
		}
	}
	t.predict()
	t.residual()
}

func (t *tile) resetContexts() {
	planes := 1
	if t.chroma {
		planes = 3
	}
	for p := range planes {
		subX, subY := t.sub(p)
		x, y := int(t.col)>>subX, int(t.row)>>subY
		w, h := max(t.w4>>subX, 1), max(t.h4>>subY, 1)
		clear(t.aboveLevel[p][x:][:w])
		clear(t.aboveDc[p][x:][:w])
		clear(t.leftLevel[p][y&31:][:h])
		clear(t.leftDc[p][y&31:][:h])
	}
}

func (t *tile) intraFrameInfo() {
	if t.h.segFirst {
		t.intraSegment()
	}
	t.readSkip()
	if !t.h.segFirst {
		t.intraSegment()
	}
	t.lossless = t.h.lossless[t.segment]
	t.readCdef()
	t.readQuantDelta()
	t.readFilterDelta()
	t.readDeltas = false
	if t.h.intrabc && t.flag(intrabcCdf) {
		t.inter, t.intrabc = true, true
		t.filters = [2]uint8{filterBilinear, filterBilinear}
		t.findVectors(false)
		t.assignVectors(false)
		return
	}
	above, left := 0, 0
	if t.above != nil {
		above = int(intraModeContext[t.above.mode])
	}
	if t.left != nil {
		left = int(intraModeContext[t.left.mode])
	}
	t.mode = uint8(t.symbol(intraFrameYModeCdf+(above*5+left)*14, 13))
	t.intraModes()
}

// intraModes reads what follows the luma mode of an intra block.
func (t *tile) intraModes() {
	angle := func(mode uint8) int {
		if t.size < block8x8 || mode < vPred || mode > d67Pred {
			return 0
		}
		return t.symbol(angleDeltaCdf+int(mode-vPred)*8, 7) - 3
	}
	t.angleY = angle(t.mode)
	if t.chroma {
		allowed := max(t.w4, t.h4) <= 8
		if t.lossless {
			allowed = subsampledSize[t.size][t.seq.subX][t.seq.subY] == block4x4
		}
		t.uvMode = uint8(t.symbol(uvModeCdf+(toInt(allowed)*13+int(t.mode))*15, 13+toInt(allowed)))
		if t.uvMode == uvCflPred {
			signs := t.symbol(cflSignCdf, 8) + 1
			u, v := signs/3, signs%3
			alpha := func(sign, other int) int {
				if sign == 0 {
					return 0
				}
				a := 1 + t.symbol(cflAlphaCdf+((sign-1)*3+other)*17, 16)
				if sign == 1 {
					return -a
				}
				return a
			}
			t.cfl[1] = alpha(u, v)
			t.cfl[2] = alpha(v, u)
		}
		t.angleUV = angle(t.uvMode)
	}
	if t.size >= block8x8 && t.w4 <= 16 && t.h4 <= 16 && t.h.screenTools {
		t.readPalettes()
	}
	if t.seq.filterIntra && t.mode == dcPred && t.paletteSize[0] == 0 && max(t.w4, t.h4) <= 8 &&
		t.flag(filterIntraCdf+int(t.size)*3) {
		t.filterMode = t.symbol(filterIntraModeCdf, 5)
	}
}

func (t *tile) intraSegment() {
	if t.h.segments {
		t.readSegment()
	}
}

func (t *tile) readSegment() {
	corner, above, left := -1, -1, -1
	if t.above != nil {
		above = int(t.above.segment)
	}
	if t.left != nil {
		left = int(t.left.segment)
	}
	if t.above != nil && t.left != nil {
		corner = int(t.at(int(t.row)-1, int(t.col)-1).segment)
	}
	guess := left
	switch {
	case above == -1:
		guess = max(left, 0)
	case left == -1 || corner == above:
		guess = above
	}
	if t.skip {
		t.segment = uint8(guess)
		return
	}
	context := 0
	if corner >= 0 {
		if corner == above && corner == left {
			context = 2
		} else if corner == above || corner == left || above == left {
			context = 1
		}
	}
	v := deinterleave(t.symbol(segmentIDCdf+context*9, 8), guess, t.h.lastSegment+1)
	t.segment = uint8(max(0, min(v, t.h.lastSegment)))
}

// deinterleave turns a distance from ref, coded nearest first, into a number below n.
func deinterleave(v, ref, n int) int {
	if ref == 0 {
		return v
	}
	if ref >= n-1 {
		return n - v - 1
	}
	near := min(2*ref, 2*(n-ref-1))
	switch {
	case v <= near && v&1 == 1:
		return ref + (v+1)>>1
	case v <= near:
		return ref - v>>1
	case 2*ref < n:
		return v
	}
	return n - (v + 1)
}

func (t *tile) readSkip() {
	if t.h.segFirst && t.active(segSkip) {
		t.skip = true
		return
	}
	t.skip = t.flag(skipCdf + 3*t.count(func(b *block) bool { return b.skip }))
}

// count is how many of the two neighbors are so.
func (t *tile) count(is func(b *block) bool) int {
	n := 0
	if t.above != nil && is(t.above) {
		n++
	}
	if t.left != nil && is(t.left) {
		n++
	}
	return n
}

func (t *tile) readCdef() {
	if t.skip || !t.h.cdef {
		return
	}
	at := func(r, c int) *int8 { return &t.cdefIndex[r>>4*t.cdefStride+c>>4] }
	r, c := int(t.row)&^15, int(t.col)&^15
	if *at(r, c) != -1 {
		return
	}
	v := int8(t.literal(t.h.cdefBits))
	for y := r; y < min(r+t.h4, t.h.miRows); y += 16 {
		for x := c; x < min(c+t.w4, t.h.miCols); x += 16 {
			*at(y, x) = v
		}
	}
}

// delta reads a change of the quantizer or a filter level.
func (t *tile) delta(at int) int {
	v := t.symbol(at, 4)
	if v == 3 {
		n := t.literal(3) + 1
		v = t.literal(n) + 1<<n + 1
	}
	if v != 0 && t.literal(1) == 1 {
		return -v
	}
	return v
}

func (t *tile) wholeSkipped() bool {
	return t.skip && t.w4 == t.h4 && t.w4 == 16<<toInt(t.seq.super128)
}

func (t *tile) readQuantDelta() {
	if t.readDeltas && !t.wholeSkipped() {
		if v := t.delta(deltaQCdf); v != 0 {
			t.quant = max(1, min(t.quant+v<<t.h.deltaQShift, 255))
		}
	}
}

func (t *tile) readFilterDelta() {
	if !t.readDeltas || !t.h.deltaLF || t.wholeSkipped() {
		return
	}
	n, at := 1, deltaLFCdf
	if t.h.deltaMulti {
		n, at = 4, deltaLFCdf+5
		if t.seq.count == 1 {
			n = 2
		}
	}
	for i := range n {
		v := t.delta(at + i*5)
		t.deltaLF[i] = int8(max(-63, min(int(t.deltaLF[i])+v<<t.h.deltaLFShift, 63)))
	}
}

// Transform sizes (5.11.15 to 5.11.17).

func (t *tile) blockTxSize() {
	largest := int(maxTxSizeRect[t.size])
	cols := t.h.miCols
	r, c := int(t.row), int(t.col)
	if t.h.txSelect && t.size > block4x4 && t.inter && !t.skip && !t.lossless {
		w, h := 1<<(txWidthLog2[largest]-2), 1<<(txHeightLog2[largest]-2)
		for y := 0; y < t.h4; y += h {
			for x := 0; x < t.w4; x += w {
				t.splitTx(r+y, c+x, largest, 0)
			}
		}
		return
	}
	t.txSize = largest
	if t.lossless {
		t.txSize = tx4x4
	} else if t.size > block4x4 && (!t.skip || !t.inter) && t.h.txSelect {
		above, left := 0, 0
		if t.above != nil {
			if above = t.aboveTxWidth(r, c); t.above.inter {
				above = int(blockWide4[t.above.size]) * 4
			}
		}
		if t.left != nil {
			if left = t.leftTxHeight(r, c); t.left.inter {
				left = int(blockHigh4[t.left.size]) * 4
			}
		}
		context := toInt(above >= 1<<txWidthLog2[largest]) + toInt(left >= 1<<txHeightLog2[largest])
		class := max(int(maxTxDepth[t.size])-1, 0)
		for range t.symbol(txDepthCdf+(class*3+context)*4, 2+min(class, 1)) {
			t.txSize = int(splitTxSize[t.txSize])
		}
	}
	for y := range min(t.h4, t.h.miRows-r) {
		line := t.interTx[(r+y)*cols+c:][:min(t.w4, cols-c)]
		for i := range line {
			line[i] = uint8(t.txSize)
		}
	}
}

func (t *tile) aboveTxWidth(row, col int) int {
	if row == int(t.row) {
		if t.above == nil {
			return 64
		}
		if b := t.grid[(row-1)*t.h.miCols+col]; b.skip && b.inter {
			return int(blockWide4[b.size]) * 4
		}
	}
	return 1 << txWidthLog2[t.interTx[(row-1)*t.h.miCols+col]]
}

func (t *tile) leftTxHeight(row, col int) int {
	if col == int(t.col) {
		if t.left == nil {
			return 64
		}
		if b := t.grid[row*t.h.miCols+col-1]; b.skip && b.inter {
			return int(blockHigh4[b.size]) * 4
		}
	}
	return 1 << txHeightLog2[t.interTx[row*t.h.miCols+col-1]]
}

func (t *tile) splitTx(row, col, size, depth int) {
	if row >= t.h.miRows || col >= t.h.miCols {
		return
	}
	wLog, hLog := txWidthLog2[size], txHeightLog2[size]
	if size != tx4x4 && depth < 2 {
		most := min(4, floorLog2(max(t.w4, t.h4))) // the square size around the block
		context := toInt(int(txSizeSqrUp[size]) != most)*3 + (4-most)*6 +
			toInt(t.aboveTxWidth(row, col) < 1<<wLog) + toInt(t.leftTxHeight(row, col) < 1<<hLog)
		if t.flag(txfmSplitCdf + context*3) {
			part := int(splitTxSize[size])
			w, h := 1<<(txWidthLog2[part]-2), 1<<(txHeightLog2[part]-2)
			for y := 0; y < 1<<(hLog-2); y += h {
				for x := 0; x < 1<<(wLog-2); x += w {
					t.splitTx(row+y, col+x, part, depth+1)
				}
			}
			return
		}
	}
	for y := range min(1<<(hLog-2), t.h.miRows-row) {
		line := t.interTx[(row+y)*t.h.miCols+col:][:min(1<<(wLog-2), t.h.miCols-col)]
		for i := range line {
			line[i] = uint8(size)
		}
	}
	t.txSize = size
}

// Palettes (5.11.46 to 5.11.50).

func (t *tile) readPalettes() {
	context := int(miWidthLog2[t.size]+miHeightLog2[t.size]) - 2
	if t.mode == dcPred {
		n := t.count(func(b *block) bool { return b.paletteSize[0] > 0 })
		if t.flag(paletteYModeCdf + (context*3+n)*3) {
			t.paletteColors(0, context)
		}
	}
	if t.chroma && t.uvMode == dcPred && t.flag(paletteUVModeCdf+toInt(t.paletteSize[0] > 0)*3) {
		t.paletteColors(1, context)
	}
}

// paletteColors reads the colors of luma (0) or both chroma planes (1).
func (t *tile) paletteColors(plane, context int) {
	size := t.symbol(paletteSizeCdf+(plane*7+context)*8, 7) + 2
	t.paletteSize[plane] = uint8(size)
	depth := t.seq.depth
	most := 1<<depth - 1
	colors := t.palette[plane][:size]
	n := 0
	var cache [16]uint16
	for _, v := range t.paletteCache(plane, cache[:0]) {
		if n == size {
			break
		}
		if t.literal(1) == 1 {
			colors[n] = v
			n++
		}
	}
	if n < size {
		colors[n] = uint16(t.literal(depth))
		if n++; n < size {
			bits := depth - 3 + t.literal(2)
			for ; n < size; n++ {
				step := t.literal(bits) + 1 - plane
				v := min(int(colors[n-1])+step, most)
				colors[n] = uint16(v)
				bits = min(bits, ceilLog2(most+plane-v))
			}
		}
	}
	slices.Sort(colors)
	if plane == 0 {
		return
	}
	colors = t.palette[2][:size]
	if t.literal(1) == 0 {
		for i := range colors {
			colors[i] = uint16(t.literal(depth))
		}
		return
	}
	bits := depth - 4 + t.literal(2)
	colors[0] = uint16(t.literal(depth))
	for i := 1; i < size; i++ {
		step := t.literal(bits)
		if step != 0 && t.literal(1) == 1 {
			step = -step
		}
		colors[i] = uint16((int(colors[i-1]) + step) & most)
	}
}

func ceilLog2(n int) int {
	if n < 2 {
		return 0
	}
	return floorLog2(n-1) + 1
}

// paletteCache is the colors of the blocks above and to the left, in order and once each.
func (t *tile) paletteCache(plane int, to []uint16) []uint16 {
	if t.above != nil && t.row&15 != 0 {
		to = append(to, t.above.palette[plane][:t.above.paletteSize[plane]]...)
	}
	if t.left != nil {
		to = append(to, t.left.palette[plane][:t.left.paletteSize[plane]]...)
	}
	slices.Sort(to)
	return slices.Compact(to)
}

func (t *tile) paletteTokens() {
	for plane, size := range t.paletteSize {
		if size == 0 {
			continue
		}
		n := int(size)
		w, h := t.w4*4, t.h4*4
		seenW, seenH := min(w, (t.h.miCols-int(t.col))*4), min(h, (t.h.miRows-int(t.row))*4)
		if plane == 1 {
			w, h, seenW, seenH = w>>t.seq.subX, h>>t.seq.subY, seenW>>t.seq.subX, seenH>>t.seq.subY
			if w < 4 {
				w, seenW = w+2, seenW+2
			}
			if h < 4 {
				h, seenH = h+2, seenH+2
			}
		}
		colors := &t.colors[plane]
		colors[0] = uint8(t.below(n))
		for i := 1; i < seenH+seenW-1; i++ {
			for x := min(i, seenW-1); x >= max(0, i-seenH+1); x-- {
				context := t.colorContext(colors, i-x, x)
				v := t.symbol(paletteColorCdf+((plane*7+n-2)*5+context)*9, n)
				colors[(i-x)*64+x] = t.order[v]
			}
		}
		for y := range seenH {
			row := colors[y*64:][:w]
			for x := seenW; x < w; x++ {
				row[x] = row[seenW-1]
			}
		}
		for y := seenH; y < h; y++ {
			copy(colors[y*64:][:w], colors[(seenH-1)*64:][:w])
		}
	}
}

// colorContext orders the colors by how likely the neighbors make them.
func (t *tile) colorContext(colors *[64 * 64]uint8, y, x int) int {
	var scores [8]uint8
	for i := range t.order {
		t.order[i] = uint8(i)
	}
	at := y*64 + x
	if x > 0 {
		scores[colors[at-1]&7] += 2
		if y > 0 {
			scores[colors[at-65]&7]++
		}
	}
	if y > 0 {
		scores[colors[at-64]&7] += 2
	}
	hash := 0
	for i := range 3 {
		best := i
		for j := i + 1; j < 8; j++ {
			if scores[j] > scores[best] {
				best = j
			}
		}
		score, color := scores[best], t.order[best]
		copy(scores[i+1:best+1], scores[i:best])
		copy(t.order[i+1:best+1], t.order[i:best])
		scores[i], t.order[i] = score, color
		hash += int(score) * int(paletteColorHashMultipliers[i])
	}
	return int(max(paletteColorContext[hash], 0))
}
