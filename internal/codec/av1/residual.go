package av1

import (
	"bytes"
	"compress/flate"
	_ "embed"
	"io"
	"math/bits"
	"sync"
)

// coefficients is what reading a transform block needs.
type coefficients struct {
	levels [64 * 36]uint8 // of the coefficients read, at most 15, on lines of twice the width
	values [32 * 32]int32
	turned [64 * 64]int32
	after  [64 * 64]int32
	line   [64]int32
}

// scan is the order coefficients are read in, and what their contexts start from. Places are
// row<<shift | column on lines with room to spare, so that no neighbor is out of bounds.
type scan struct {
	order       []uint16
	base, more  []uint8 // by place: added to the context of the level, and of what is above 2
	shift       int
	near        [5]int // the places that tell how large a level is, and the three that tell more
	nearMore    [3]int
	twoWay      bool
	widthLog    int
	width, high int
}

const (
	bothWays = iota
	rowsOnly // the row transform is the identity's opposite: coefficients gather in columns
	columnsOnly
)

var (
	scans     [19][3]scan
	scansOnce sync.Once
)

// makeScans works out the orders of 5.11.41: diagonals, or whole rows or columns where a
// transform goes one way only. Scan tables of the specification follow this rule.
func makeScans() {
	for size := range scans {
		wLog, hLog := min(int(txWidthLog2[size]), 5), min(int(txHeightLog2[size]), 5)
		w, h := 1<<wLog, 1<<hLog
		for class := range 3 {
			s := &scans[size][class]
			s.shift, s.widthLog, s.width, s.high = wLog+1, wLog, w, h
			line := 1 << s.shift
			s.near, s.nearMore = [5]int{1, line, line + 1, 2, 2 * line}, [3]int{1, line, line + 1}
			s.twoWay = class == bothWays
			put := func(y, x int) { s.order = append(s.order, uint16(y<<s.shift|x)) }
			switch class {
			case rowsOnly:
				s.near, s.nearMore = [5]int{1, line, 2, 3, 4}, [3]int{1, line, 2}
				for x := range w {
					for y := range h {
						put(y, x)
					}
				}
			case columnsOnly:
				s.near, s.nearMore = [5]int{1, line, 2 * line, 3 * line, 4 * line}, [3]int{1, line, 2 * line}
				for y := range h {
					for x := range w {
						put(y, x)
					}
				}
			default:
				for sum := range w + h - 1 {
					for i := range sum + 1 {
						// The longer way comes first; in a square the ways alternate.
						y := i
						if w > h || w == h && sum&1 == 0 {
							y = sum - i
						}
						if y < h && sum-y < w {
							put(y, sum-y)
						}
					}
				}
			}
			s.base, s.more = make([]uint8, h<<s.shift), make([]uint8, h<<s.shift)
			for y := range h {
				for x := range w {
					at := y<<s.shift | x
					along := y
					if class == rowsOnly {
						along = x
					}
					near := along == 0
					if s.twoWay {
						s.base[at] = coeffBaseCtxOffset[size][min(y, 4)][min(x, 4)]
						near = y < 2 && x < 2
					} else {
						s.base[at] = uint8(26 + 5*min(along, 2))
					}
					if s.more[at] = 14; near {
						s.more[at] = 7
					}
				}
			}
			s.more[0] = 0
		}
	}
}

//go:embed matrices.bin
var packedMatrices []byte

// matrices are the weights of coefficients by level, luma or chroma, and place.
var matrices = sync.OnceValue(func() []byte {
	m, err := io.ReadAll(flate.NewReader(bytes.NewReader(packedMatrices)))
	if err != nil || len(m) != 15*2*3344 {
		panic("AV1 matrices")
	}
	return m
})

// matrixOffset is where a transform size's weights begin.
var matrixOffset = [19]uint16{0, 16, 80, 336, 336, 1360, 1392, 1424, 1552, 1680, 2192, 336, 336, 2704, 2768, 2832, 3088, 1680, 2192}

// residual reads and adds what the prediction lacks, for the whole block (5.11.34).
func (t *tile) residual() {
	planes := 1
	if t.chroma {
		planes = 3
	}
	size := int(t.size)
	wide, high := max(1, t.w4>>4), max(1, t.h4>>4)
	if wide > 1 || high > 1 {
		size = block64x64
	}
	for chunkY := range high {
		for chunkX := range wide {
			row, col := int(t.row)+chunkY<<4, int(t.col)+chunkX<<4
			for p := range planes {
				subX, subY := t.sub(p)
				tx := t.planeTx(p)
				part := subsampledSize[size][subX][subY]
				w, h := int(blockWide4[part]), int(blockHigh4[part])
				if t.inter && !t.lossless && p == 0 {
					t.transformTree(row, col, w, h)
					continue
				}
				x, y := col>>subX, row>>subY
				stepX, stepY := 1<<(txWidthLog2[tx]-2), 1<<(txHeightLog2[tx]-2)
				for dy := 0; dy < h; dy += stepY {
					for dx := 0; dx < w; dx += stepX {
						t.transformBlock(p, x+dx, y+dy, tx)
					}
				}
			}
		}
	}
}

// planeTx is the transform size of a plane of the block.
func (t *tile) planeTx(plane int) int {
	if t.lossless {
		return tx4x4
	}
	if plane == 0 {
		return t.txSize
	}
	tx := int(maxTxSizeRect[subsampledSize[t.size][t.seq.subX][t.seq.subY]])
	switch tx {
	case tx64x64, tx32x64, tx64x32:
		return tx32x32
	case tx16x64:
		return tx16x32
	case tx64x16:
		return tx32x16
	}
	return tx
}

func (t *tile) transformTree(row, col, w, h int) {
	if row >= t.h.miRows || col >= t.h.miCols {
		return
	}
	size := t.interTx[row*t.h.miCols+col]
	txW, txH := 1<<(txWidthLog2[size]-2), 1<<(txHeightLog2[size]-2)
	if w <= txW && h <= txH {
		t.transformBlock(0, col, row, sizeOf(w, h))
		return
	}
	halfW, halfH := w, h
	if w >= h {
		halfW = w / 2
	}
	if h >= w {
		halfH = h / 2
	}
	for y := 0; y < h; y += halfH {
		for x := 0; x < w; x += halfW {
			t.transformTree(row+y, col+x, halfW, halfH)
		}
	}
}

// sizeOf is the transform size of w by h units.
func sizeOf(w, h int) int {
	for size := range txWidthLog2 {
		if 4*w == 1<<txWidthLog2[size] && 4*h == 1<<txHeightLog2[size] {
			return size
		}
	}
	panic("transform of a size there is none of")
}

// transformBlock predicts an intra block and adds the residual, at a place in units of the
// plane's 4x4 samples (5.11.35).
func (t *tile) transformBlock(plane, x, y, size int) {
	subX, subY := t.sub(plane)
	if x >= t.h.miCols>>subX || y >= t.h.miRows>>subY {
		return
	}
	stepX, stepY := 1<<(txWidthLog2[size]-2), 1<<(txHeightLog2[size]-2)
	mask := 15
	if t.seq.super128 {
		mask = 31
	}
	inX, inY := x&(mask>>subX), y&(mask>>subY)
	decoded := &t.decoded[plane]
	if !t.inter {
		if t.paletteSize[min(plane, 1)] > 0 {
			t.predictPalette(plane, x*4, y*4, stepX*4, stepY*4)
		} else {
			mode, kind := int(t.mode), t.aboveLeft(plane, x, y)
			if plane > 0 {
				if mode = int(t.uvMode); mode == uvCflPred {
					mode = dcPred
				}
			}
			kind.aboveRight = decoded[inY]>>(inX+stepX+1)&1 == 1
			kind.belowLeft = decoded[inY+stepY+1]>>inX&1 == 1
			t.predictIntra(plane, x*4, y*4, mode, int(txWidthLog2[size]), int(txHeightLog2[size]), kind)
			if plane > 0 && t.uvMode == uvCflPred {
				t.predictFromLuma(plane, x*4, y*4, stepX*4, stepY*4)
			}
		}
		if plane == 0 {
			t.lumaW, t.lumaH = (x+stepX)*4, (y+stepY)*4
		}
	}
	if !t.skip {
		t.readCoefficients(plane, x, y, size)
	}
	tx := t.filterTx[plane]
	cols := t.h.miCols >> subX
	for i := range stepY {
		if y+i < t.h.miRows>>subY {
			line := tx[(y+i)*cols+x:][:min(stepX, cols-x)]
			for j := range line {
				line[j] = uint8(size)
			}
		}
		decoded[inY+i+1] |= (1<<stepX - 1) << (inX + 1)
	}
}

// txSet is which transform types a size can have (5.11.48).
func (t *tile) txSet(size int) int {
	square, up := txSizeSqr[size], txSizeSqrUp[size]
	switch {
	case up > tx32x32:
		return txSetDctonly
	case t.inter && (t.h.reducedTx || up == tx32x32):
		return txSetInter3
	case t.inter && square == tx16x16:
		return txSetInter2
	case t.inter:
		return txSetInter1
	case up == tx32x32:
		return txSetDctonly
	case t.h.reducedTx || square == tx16x16:
		return txSetIntra2
	}
	return txSetIntra1
}

// readKind reads the transform type of a luma block and keeps it for chroma.
func (t *tile) readKind(x, y, size int) int {
	kind := dctDct
	if set := t.txSet(size); set > 0 && t.h.segmentQuant(int(t.segment), t.h.quant) > 0 {
		square := int(txSizeSqr[size])
		mode := int(t.mode)
		if t.filterMode >= 0 {
			mode = int(filterIntraModeToIntraDir[t.filterMode])
		}
		switch {
		case t.inter && set == txSetInter1:
			kind = int(txTypeInterInvSet1[t.symbol(interTxType1Cdf+square*17, 16)])
		case t.inter && set == txSetInter2:
			kind = int(txTypeInterInvSet2[t.symbol(interTxType2Cdf, 12)])
		case t.inter:
			kind = int(txTypeInterInvSet3[t.symbol(interTxType3Cdf+square*3, 2)])
		case set == txSetIntra1:
			kind = int(txTypeIntraInvSet1[t.symbol(intraTxType1Cdf+(square*13+mode)*8, 7)])
		default:
			kind = int(txTypeIntraInvSet2[t.symbol(intraTxType2Cdf+(square*13+mode)*6, 5)])
		}
	}
	t.keepKind(x, y, size, kind)
	return kind
}

func (t *tile) keepKind(x, y, size, kind int) {
	cols := t.h.miCols
	w := min(1<<(txWidthLog2[size]-2), cols-x)
	for i := range min(1<<(txHeightLog2[size]-2), t.h.miRows-y) {
		line := t.txTypes[(y+i)*cols+x:][:w]
		for j := range line {
			line[j] = uint8(kind)
		}
	}
}

// chromaKind is the transform type of a chroma block (5.11.40).
func (t *tile) chromaKind(x, y, size int) int {
	if t.lossless || txSizeSqrUp[size] > tx32x32 {
		return dctDct
	}
	set := t.txSet(size)
	if t.inter {
		row, col := max(int(t.row), y<<t.seq.subY), max(int(t.col), x<<t.seq.subX)
		kind := int(t.txTypes[row*t.h.miCols+col])
		if set == 0 || set == txSetInter2 && kind >= vAdst || set == txSetInter3 && kind != dctDct && kind != idtx {
			return dctDct
		}
		return kind
	}
	kind := int(modeToTxfm[t.uvMode])
	if set == 0 || set == txSetIntra2 && kind > adstAdst && kind != idtx {
		return dctDct
	}
	return kind
}

// skipContext is for whether a transform block has any coefficients.
func (t *tile) skipContext(plane, size int, above, left, aboveDc, leftDc []uint8) int {
	if plane == 0 {
		top, side := 0, 0
		for _, v := range above {
			top = max(top, int(v))
		}
		for _, v := range left {
			side = max(side, int(v))
		}
		switch low, high := min(top, side), max(top, side); {
		case t.w4*4 == 1<<txWidthLog2[size] && t.h4*4 == 1<<txHeightLog2[size]:
			return 0
		case high == 0:
			return 1
		case low == 0:
			return 2 + toInt(high > 3)
		case high <= 3:
			return 4
		case low <= 3:
			return 5
		}
		return 6
	}
	var top, side uint8
	for i, v := range above {
		top |= v | aboveDc[i]
	}
	for i, v := range left {
		side |= v | leftDc[i]
	}
	context := 7 + toInt(top != 0) + toInt(side != 0)
	part := subsampledSize[t.size][t.seq.subX][t.seq.subY]
	if miWidthLog2[part]+miHeightLog2[part]+4 > txWidthLog2[size]+txHeightLog2[size] {
		context += 3
	}
	return context
}

func fill(s []uint8, v uint8) {
	for i := range s {
		s[i] = v
	}
}

// readCoefficients reads a transform block and adds it to the picture (5.11.39 and 7.12.3).
func (t *tile) readCoefficients(plane, x, y, size int) {
	subX, subY := t.sub(plane)
	wLog, hLog := int(txWidthLog2[size]), int(txHeightLog2[size])
	w4, h4 := min(1<<(wLog-2), t.h.miCols>>subX-x), min(1<<(hLog-2), t.h.miRows>>subY-y)
	above, aboveDc := t.aboveLevel[plane][x:][:w4], t.aboveDc[plane][x:][:w4]
	left, leftDc := t.leftLevel[plane][y&31:][:h4], t.leftDc[plane][y&31:][:h4]
	class := int(txSizeSqr[size]+txSizeSqrUp[size]+1) >> 1
	kindOf := min(plane, 1)
	if t.flag(txbSkipCdf + (class*13+t.skipContext(plane, size, above, left, aboveDc, leftDc))*3) {
		if plane == 0 {
			t.keepKind(x, y, size, dctDct)
		}
		fill(above, 0)
		fill(aboveDc, 0)
		fill(left, 0)
		fill(leftDc, 0)
		return
	}
	var kind int
	if plane == 0 {
		kind = t.readKind(x, y, size)
	} else {
		kind = t.chromaKind(x, y, size)
	}
	direction := bothWays
	switch kind {
	case vDct, vAdst, vFlipadst:
		direction = columnsOnly
	case hDct, hAdst, hFlipadst:
		direction = rowsOnly
	}
	s := &scans[size][direction]

	// How many there are: a power of two, then what is above it.
	multi := s.widthLog + bits.TrailingZeros(uint(s.high)) - 4
	count := t.symbol(eobPtCdf+((multi*2+kindOf)*2+toInt(direction != bothWays && multi < 5))*12, 5+multi) + 1
	if count > 2 {
		extra := count - 3
		high := toInt(t.flag(eobExtraCdf + ((class*2+kindOf)*9+extra)*3))
		count = 1<<(count-2) + 1 + high<<extra + t.literal(extra)
	}

	levels := t.levels[:(s.high+4)<<s.shift]
	base := coeffBaseCdf + (class*2+kindOf)*42*5
	more := coeffBrCdf + (min(class, 3)*2+kindOf)*21*5
	n0, n1, n2, n3, n4 := s.near[0], s.near[1], s.near[2], s.near[3], s.near[4]
	m0, m1, m2 := s.nearMore[0], s.nearMore[1], s.nearMore[2]
	rows, cols := 0, 0
	for i := count - 1; i >= 0; i-- {
		at := int(s.order[i])
		near := levels[at:][:len(levels)-at]
		var level int
		if i == count-1 {
			context := 0
			if total := s.high << s.widthLog; i > total/4 {
				context = 3
			} else if i > total/8 {
				context = 2
			} else if i > 0 {
				context = 1
			}
			level = 1 + t.symbol(coeffBaseEobCdf+((class*2+kindOf)*4+context)*4, 3)
		} else {
			context := 0
			if i > 0 || !s.twoWay {
				sum := min(near[n0], 3) + min(near[n1], 3) + min(near[n2], 3) + min(near[n3], 3) + min(near[n4], 3)
				context = int(min((sum+1)>>1, 4) + s.base[at])
			}
			level = t.symbol(base+context*5, 4)
		}
		if level == 0 {
			continue
		}
		if level > 2 {
			sum := near[m0] + near[m1] + near[m2]
			odds := more + int(min((sum+1)>>1, 6)+s.more[at])*5
			for range 4 {
				v := t.symbol(odds, 4)
				level += v
				if v < 3 {
					break
				}
			}
		}
		levels[at] = uint8(level)
		rows, cols = max(rows, at>>s.shift), max(cols, at&(1<<s.shift-1))
	}
	rows++
	cols++

	// Signs, the rest of large levels, and what each stands for.
	q := t.h.segmentQuant(int(t.segment), t.currentQuant())
	dc, ac := t.quantizers(plane, q)
	var weights []byte
	if level := t.h.matrixLevel[plane]; t.h.matrices && kind < idtx && level < 15 && !t.lossless {
		weights = matrices()[(level*2+kindOf)*3344+int(matrixOffset[size]):]
	}
	down := 0
	switch size {
	case tx32x32, tx16x32, tx32x16, tx16x64, tx64x16:
		down = 1
	case tx64x64, tx32x64, tx64x32:
		down = 2
	}
	most := 1<<(7+t.seq.depth) - 1
	total, dcKind := 0, uint8(0)
	mask := 1<<s.shift - 1
	for i := range count {
		at := int(s.order[i])
		level := int(levels[at])
		if level == 0 {
			continue
		}
		var negative bool
		if i == 0 {
			negative = t.flag(dcSignCdf + (kindOf*3+signContext(aboveDc, leftDc))*3)
		} else {
			negative = t.evenly(1 << 14)
		}
		if level > 14 {
			level += t.golomb()
		}
		if at == 0 {
			dcKind = 2 - uint8(toInt(negative))
		}
		level &= 0xfffff
		total += level
		place := at>>s.shift<<s.widthLog | at&mask
		by := ac
		if at == 0 {
			by = dc
		}
		if weights != nil {
			by = (by*int(weights[place]) + 16) >> 5
		}
		v := level * by & 0xffffff >> down
		if negative {
			t.values[place] = int32(-min(v, most+1))
		} else {
			t.values[place] = int32(min(v, most))
		}
	}
	clear(levels[:rows<<s.shift])
	level := uint8(min(63, total))
	fill(above, level)
	fill(aboveDc, dcKind)
	fill(left, level)
	fill(leftDc, dcKind)

	stride := t.cur.strides[plane]
	t.transform(t.cur.planes[plane][y*4*stride+x*4:], stride, size, kind, rows, cols, t.seq.depth, t.lossless)
}

// currentQuant is the quantizer index in force, before the segment's change.
func (t *tile) currentQuant() int {
	if t.h.deltaQ {
		return t.quant
	}
	return t.h.quant
}

// quantizers are what levels of the first and of other coefficients are multiplied by.
func (t *tile) quantizers(plane, q int) (dc, ac int) {
	deltaDc, deltaAc := t.h.yDc, 0
	switch plane {
	case 1:
		deltaDc, deltaAc = t.h.uDc, t.h.uAc
	case 2:
		deltaDc, deltaAc = t.h.vDc, t.h.vAc
	}
	depth := (t.seq.depth - 8) >> 1
	return int(dcQlookup[depth][max(0, min(q+deltaDc, 255))]), int(acQlookup[depth][max(0, min(q+deltaAc, 255))])
}

func signContext(above, left []uint8) int {
	sum := 0
	for _, s := range [2][]uint8{above, left} {
		for _, v := range s {
			sum += int(v>>1) - int(v&1)
		}
	}
	if sum < 0 {
		return 1
	}
	return toInt(sum > 0) * 2
}

// golomb is what a level has above 14.
func (t *tile) golomb() int {
	n := 0
	for !t.evenly(1 << 14) {
		if n++; n == 20 {
			return 0 // damaged
		}
	}
	return 1<<n + t.literal(n) - 1
}
