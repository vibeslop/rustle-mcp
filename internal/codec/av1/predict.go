package av1

import "sync"

// Prediction from other pictures (5.11.33 and 7.11.3).

const (
	widest = 128
	// What two predictions are kept less, so that both fit 16 bits: filters overshoot.
	bias = 1 << 13
)

type inters struct {
	preds  [2][widest * widest]int16 // of a block predicted from two pictures
	lone   [widest * widest]uint16   // a prediction to blend into the picture
	middle [(2*widest + 16) * widest]int16
	mask   [widest * widest]uint8
	border [(2*widest + 16) * (2*widest + 16)]uint16
	shape  [32 * 32]int16 // of luma, for chroma
	local  warp
	bent   shear
}

// scale is how a reference's size relates to the picture's, in 1<<14ths.
type scale struct {
	scaled       bool
	x, y         int
	stepX, stepY int
}

func scaleTo(refW, refH, w, h int) scale {
	s := scale{x: (refW<<14 + w/2) / w, y: (refH<<14 + h/2) / h}
	s.scaled = s.x != 1<<14 || s.y != 1<<14
	s.stepX, s.stepY = (s.x+8)>>4, (s.y+8)>>4
	return s
}

// predict makes the prediction of a block that is not intra, all planes of it, and the intra
// half of one that is both.
func (t *tile) predict() {
	if !t.inter {
		return
	}
	planes := 1
	if t.chroma {
		planes = 3
	}
	if t.motion == motionWarp {
		t.fitWarp()
	}
	mask := 15
	if t.seq.super128 {
		mask = 31
	}
	for p := range planes {
		subX, subY := t.sub(p)
		size := subsampledSize[t.size][subX][subY]
		w, h := int(blockWide4[size]), int(blockHigh4[size])
		x, y := int(t.col)>>subX, int(t.row)>>subY
		if t.interintra >= 0 {
			have := t.aboveLeft(p, x, y)
			inX, inY := x&(mask>>subX), y&(mask>>subY)
			have.aboveRight = t.decoded[p][inY]>>(inX+w+1)&1 == 1
			have.belowLeft = t.decoded[p][inY+h+1]>>inX&1 == 1
			t.predictIntra(p, x*4, y*4, t.interintra, int(miWidthLog2[size])+2, int(miHeightLog2[size])+2, have)
		}
		// Chroma of the smallest blocks is shared, each quarter moving with its own block.
		down, across := toInt(subY == 1 && t.h4 == 1), toInt(subX == 1 && t.w4 == 1)
		apart := down+across > 0
		if apart {
			for r := range down + 1 {
				for c := range across + 1 {
					if t.grid[(int(t.row)-r)*t.h.miCols+int(t.col)-c].intra() {
						apart = false
					}
				}
			}
		}
		if !apart {
			t.predictFrom(p, x*4, y*4, w*4, h*4, t.block)
			continue
		}
		partW, partH := w*4>>across, h*4>>down
		for r := range down + 1 {
			for c := range across + 1 {
				b := t.grid[(int(t.row)-down+r)*t.h.miCols+int(t.col)-across+c]
				t.predictFrom(p, x*4+c*partW, y*4+r*partH, partW, partH, b)
			}
		}
	}
}

// predictFrom predicts w by h samples of a plane with b's vectors.
func (t *tile) predictFrom(plane, x, y, w, h int, b *block) {
	stride := t.cur.strides[plane]
	to := t.cur.planes[plane][y*stride+x:]
	if b.single() {
		if t.interintra < 0 {
			t.fetch(plane, 0, x, y, w, h, b, to, stride, nil)
			if t.motion == motionObmc {
				t.overlap(plane, w, h)
			}
			return
		}
		t.fetch(plane, 0, x, y, w, h, b, t.lone[:], widest, nil)
		if !t.wedge {
			t.fadeMask(w, h)
		} else if plane == 0 {
			t.wedgeMask(w, h)
		}
		for i := range h {
			row, from := to[i*stride:][:w], t.lone[i*widest:][:w]
			for j, v := range from {
				m := uint32(t.maskAt(plane, i, j, !t.wedge))
				row[j] = uint16((m*uint32(row[j]) + (64-m)*uint32(v) + 32) >> 6)
			}
		}
		return
	}
	t.fetch(plane, 0, x, y, w, h, b, nil, widest, t.preds[0][:])
	t.fetch(plane, 1, x, y, w, h, b, nil, widest, t.preds[1][:])
	post := t.postRound()
	most := int32(1)<<t.seq.depth - 1
	switch t.compoundKind {
	case compoundAverage, compoundDistance:
		one, two, shift := int32(1), int32(1), post+1
		if t.compoundKind == compoundDistance {
			one, two = t.distanceWeights(b)
			shift = post + 4
		}
		add := (one+two)*bias + 1<<shift>>1
		for i := range h {
			row, a, b := to[i*stride:][:w], t.preds[0][i*widest:][:w], t.preds[1][i*widest:][:w]
			if one == two {
				for j, v := range a {
					row[j] = uint16(max(0, min((int32(v)+int32(b[j])+add)>>shift, most)))
				}
				continue
			}
			for j, v := range a {
				row[j] = uint16(max(0, min((int32(v)*one+int32(b[j])*two+add)>>shift, most)))
			}
		}
		return
	}
	if plane == 0 {
		if t.compoundKind == compoundWedge {
			t.wedgeMask(w, h)
		} else {
			t.differenceMask(w, h, t.seq.depth-8+post)
		}
	}
	add := int32(64*bias) + 1<<(6+post)>>1
	for i := range h {
		row, a, b := to[i*stride:][:w], t.preds[0][i*widest:][:w], t.preds[1][i*widest:][:w]
		for j, v := range a {
			m := t.maskAt(plane, i, j, false)
			row[j] = uint16(max(0, min((int32(v)*m+int32(b[j])*(64-m)+add)>>(6+post), most)))
		}
	}
}

// firstRound is how many bits the first of two filters drops, and postRound how many are
// left to drop from two predictions.
func (t *tile) firstRound() int { return 3 + toInt(t.seq.depth == 12)*2 }
func (t *tile) postRound() int  { return 7 - t.firstRound() }

// fetch predicts from one picture, either finished samples or, in pred, one of two halves.
func (t *tile) fetch(plane, list, x, y, w, h int, b *block, to []uint16, toStride int, pred []int16) {
	ref := b.refs[list]
	subX, subY := t.sub(plane)
	from, sizes := t.cur, &unscaled
	lastX, lastY := t.h.miCols*4>>subX-1, t.h.miRows*4>>subY-1
	if !b.intrabc {
		from = t.from[ref]
		sizes = &t.scales[ref]
		lastX, lastY = (from.upscaled+subX)>>subX-1, (from.height+subY)>>subY-1
		if w >= 8 && h >= 8 && !t.h.integerMv {
			if t.motion == motionWarp && t.bent.ok {
				t.warped(from, plane, lastX, lastY, x, y, w, h, &t.local, &t.bent, to, toStride, pred)
				return
			}
			if (t.mode == globalmv || t.mode == globalGlobalmv) && t.h.warps[ref].kind > translation &&
				!sizes.scaled && t.shears[ref].ok {
				t.warped(from, plane, lastX, lastY, x, y, w, h, &t.h.warps[ref], &t.shears[ref], to, toStride, pred)
				return
			}
		}
	}
	atX, atY := x<<4+2*int(b.mvs[list].x)>>subX, y<<4+2*int(b.mvs[list].y)>>subY
	kindX, kindY := int(b.filters[1]), int(b.filters[0])
	if w <= 4 && kindX < filterBilinear {
		kindX = 4 + kindX&1
	}
	if h <= 4 && kindY < filterBilinear {
		kindY = 4 + kindY&1
	}
	plain, stride := from.planes[plane], from.strides[plane]
	most := int32(1)<<t.seq.depth - 1
	round := t.firstRound()
	if sizes.scaled {
		startX := round2Signed((atX+8)*sizes.x-8<<14, 8) + 32
		startY := round2Signed((atY+8)*sizes.y-8<<14, 8) + 32
		wide := ((w-1)*sizes.stepX+startX&1023)>>10 + 8
		high := ((h-1)*sizes.stepY+startY&1023)>>10 + 8
		src, stride := t.window(plain, stride, lastX, lastY, startX>>10-3, startY>>10-3, wide, high)
		for r := range high {
			line, out := src[r*stride:][:wide], t.middle[r*widest:][:w]
			p := startX & 1023
			for c := range out {
				taps, f := &subpelFilters[kindX][p>>6&15], line[p>>10:][:8]
				s := 1 << round >> 1
				for i, v := range taps {
					s += int(v) * int(f[i])
				}
				out[c] = int16(s >> round)
				p += sizes.stepX
			}
		}
		p := startY & 1023
		for r := range h {
			taps, at := widen(&subpelFilters[kindY][p>>6&15]), p>>10*widest
			if pred != nil {
				down(pred[r*widest:], widest, t.middle[at:], widest, w, 1, taps, 64-bias<<7, 7, -1<<15, 1<<15-1)
			} else {
				down(to[r*toStride:], toStride, t.middle[at:], widest, w, 1, taps, 1<<(14-round)>>1, 14-round, 0, most)
			}
			p += sizes.stepY
		}
		return
	}
	fx, fy := atX&15, atY&15
	atX, atY = atX>>4, atY>>4
	// Only what the filters reach is asked for, so that fewer blocks touch the edge.
	left, top, wide, high := 0, 0, w, h
	if fx != 0 {
		left, wide = 3, w+7
	}
	if fy != 0 {
		top, high = 3, h+7
	}
	src, stride := t.window(plain, stride, lastX, lastY, atX-left, atY-top, wide, high)
	tapsX, tapsY := widen(&subpelFilters[kindX][fx]), widen(&subpelFilters[kindY][fy])
	switch {
	case fx == 0 && fy == 0:
		for r := range h {
			row := src[r*stride:][:w]
			if pred == nil {
				copy(to[r*toStride:][:w], row)
				continue
			}
			out := pred[r*widest:][:w]
			for c, v := range row {
				out[c] = int16(int32(v)<<(7-round) - bias)
			}
		}
	case fy == 0 && pred == nil:
		across(to, toStride, src, stride, w, h, tapsX, 64+1<<round>>1, 7, 0, most)
	case fy == 0:
		across(pred, widest, src, stride, w, h, tapsX, 1<<round>>1-bias<<round, round, -1<<15, 1<<15-1)
	case fx == 0 && pred == nil:
		down(to, toStride, src, stride, w, h, tapsY, 64, 7, 0, most)
	case fx == 0:
		down(pred, widest, src, stride, w, h, tapsY, 1<<round>>1-bias<<round, round, -1<<15, 1<<15-1)
	default:
		across(t.middle[:], widest, src, stride, w, h+7, tapsX, 1<<round>>1, round, -1<<15, 1<<15-1)
		if pred == nil {
			down(to, toStride, t.middle[:], widest, w, h, tapsY, 1<<(14-round)>>1, 14-round, 0, most)
		} else {
			down(pred, widest, t.middle[:], widest, w, h, tapsY, 64-bias<<7, 7, -1<<15, 1<<15-1)
		}
	}
}

var unscaled = scale{x: 1 << 14, y: 1 << 14, stepX: 1 << 10, stepY: 1 << 10}

func widen(t *[8]int16) *[8]int32 {
	var w [8]int32
	for i, v := range t {
		w[i] = int32(v)
	}
	return &w
}

// window is w by h samples of a plane from x, y. Past its edges the last ones repeat.
func (t *tile) window(from []uint16, stride, lastX, lastY, x, y, w, h int) ([]uint16, int) {
	if x >= 0 && y >= 0 && x+w-1 <= lastX && y+h-1 <= lastY {
		return from[y*stride+x:], stride
	}
	const wide = 2*widest + 16
	before := max(0, min(-x, w))
	inside := max(0, min(lastX+1-x, w)-before)
	for r := range h {
		row := from[max(0, min(y+r, lastY))*stride:][:lastX+1]
		out := t.border[r*wide:][:w]
		if inside == 0 {
			v := row[lastX]
			if x < 0 {
				v = row[0]
			}
			fill16(out, v)
			continue
		}
		fill16(out[:before], row[0])
		copy(out[before:][:inside], row[x+before:])
		fill16(out[before+inside:], row[lastX])
	}
	return t.border[:], wide
}

// across filters rows: each sample is made of the eight from its own place on.
func across[T uint16 | int16](to []T, toStride int, from []uint16, stride, w, h int, t *[8]int32, add int, shift int, low, high int32) {
	plus := int32(add)
	sh := uint(shift) & 31
	if t[0]|t[7] == 0 {
		t1, t2, t3, t4, t5, t6 := t[1], t[2], t[3], t[4], t[5], t[6]
		for r := range h {
			row, f := to[r*toStride:][:w], from[r*stride+1:][:w+5]
			for c := range row {
				g := f[c : c+6 : c+6]
				s := t1*int32(g[0]) + t2*int32(g[1]) + t3*int32(g[2]) + t4*int32(g[3]) + t5*int32(g[4]) + t6*int32(g[5])
				row[c] = T(max(low, min((s+plus)>>sh, high)))
			}
		}
		return
	}
	for r := range h {
		row, f := to[r*toStride:][:w], from[r*stride:][:w+7]
		for c := range row {
			g := f[c : c+8 : c+8]
			s := t[0]*int32(g[0]) + t[1]*int32(g[1]) + t[2]*int32(g[2]) + t[3]*int32(g[3]) +
				t[4]*int32(g[4]) + t[5]*int32(g[5]) + t[6]*int32(g[6]) + t[7]*int32(g[7])
			row[c] = T(max(low, min((s+plus)>>sh, high)))
		}
	}
}

// down filters columns: each sample is made of the eight from its own place down.
func down[T, F uint16 | int16](to []T, toStride int, from []F, stride, w, h int, t *[8]int32, add int, shift int, low, high int32) {
	plus := int32(add)
	sh := uint(shift) & 31
	t0, t1, t2, t3, t4, t5, t6, t7 := t[0], t[1], t[2], t[3], t[4], t[5], t[6], t[7]
	for r := range h {
		row := to[r*toStride:][:w]
		at := r * stride
		b, c, d, e, f, g := from[at+stride:][:w], from[at+2*stride:][:w], from[at+3*stride:][:w],
			from[at+4*stride:][:w], from[at+5*stride:][:w], from[at+6*stride:][:w]
		if t0|t7 == 0 {
			for i := range row {
				s := t1*int32(b[i]) + t2*int32(c[i]) + t3*int32(d[i]) + t4*int32(e[i]) + t5*int32(f[i]) + t6*int32(g[i])
				row[i] = T(max(low, min((s+plus)>>sh, high)))
			}
			continue
		}
		a, z := from[at:][:w], from[at+7*stride:][:w]
		for i := range row {
			s := t0*int32(a[i]) + t1*int32(b[i]) + t2*int32(c[i]) + t3*int32(d[i]) +
				t4*int32(e[i]) + t5*int32(f[i]) + t6*int32(g[i]) + t7*int32(z[i])
			row[i] = T(max(low, min((s+plus)>>sh, high)))
		}
	}
}

// Warps (7.11.3.5 to 7.11.3.8).

// shear is a warp as a horizontal and a vertical step.
type shear struct {
	ok                        bool
	alpha, beta, gamma, delta int
}

func (w *warp) shear() shear {
	p := &w.p
	if p[2] <= 0 {
		return shear{}
	}
	small := func(v int) int { return max(-1<<15, min(v, 1<<15-1)) }
	reduce := func(v int) int { return round2Signed(v, 6) << 6 }
	factor, shift := divisor(int(p[2]))
	s := shear{
		alpha: reduce(small(int(p[2]) - 1<<gmBits)),
		beta:  reduce(small(int(p[3]))),
		gamma: reduce(small(round2Signed(int(p[4])<<gmBits*factor, shift))),
		delta: reduce(small(int(p[5]) - round2Signed(int(p[3])*int(p[4])*factor, shift) - 1<<gmBits)),
	}
	s.ok = 4*abs(s.alpha)+7*abs(s.beta) < 1<<gmBits && 4*abs(s.gamma)+4*abs(s.delta) < 1<<gmBits
	return s
}

// divisor is what to multiply by and then shift by to divide by d.
func divisor(d int) (factor, shift int) {
	size := abs(d)
	n := floorLog2(size)
	e := size - 1<<n
	if n > 8 {
		e = (e + 1<<(n-8)>>1) >> (n - 8)
	} else {
		e <<= 8 - n
	}
	factor = int(divLut[e])
	if d < 0 {
		factor = -factor
	}
	return factor, n + 14
}

// fitWarp finds the warp that best explains how the neighbors moved.
func (t *tile) fitWarp() {
	t.bent.ok = false
	var a00, a01, a11, bx0, bx1, by0, by1 int
	midY, midX := int(t.row)*4+t.h4*2-1, int(t.col)*4+t.w4*2-1
	mvY, mvX := int(t.mvs[0].y), int(t.mvs[0].x)
	product := func(a, b int) int { return (a*b)>>2 + a + b }
	for _, s := range t.samples[:t.sampled] {
		sy, sx := int(s[0])-midY*8, int(s[1])-midX*8
		dy, dx := int(s[2])-midY*8-mvY, int(s[3])-midX*8-mvX
		if abs(sx-dx) >= 256 || abs(sy-dy) >= 256 {
			continue
		}
		a00 += product(sx, sx) + 8
		a01 += product(sx, sy) + 4
		a11 += product(sy, sy) + 8
		bx0 += product(sx, dx) + 8
		bx1 += product(sy, dx) + 4
		by0 += product(sx, dy) + 4
		by1 += product(sy, dy) + 8
	}
	det := a00*a11 - a01*a01
	if det == 0 {
		return
	}
	factor, shift := divisor(det)
	if shift -= gmBits; shift < 0 {
		factor, shift = factor<<-shift, 0
	}
	part := func(v, middle int) int {
		return max(middle-1<<13+1, min(round2Signed(v*factor, shift), middle+1<<13-1))
	}
	const one = 1 << gmBits
	p2, p3 := part(a11*bx0-a01*bx1, one), part(a00*bx1-a01*bx0, 0)
	p4, p5 := part(a11*by0-a01*by1, 0), part(a00*by1-a01*by0, one)
	vx := mvX<<(gmBits-3) - (midX*(p2-one) + midY*p3)
	vy := mvY<<(gmBits-3) - (midX*p4 + midY*(p5-one))
	far := func(v int) int32 { return int32(max(-1<<23, min(v, 1<<23-1))) }
	t.local.p = [6]int32{far(vx), far(vy), int32(p2), int32(p3), int32(p4), int32(p5)}
	t.bent = t.local.shear()
}

func (t *tile) warped(from *frame, plane, lastX, lastY, x, y, w, h int, by *warp, s *shear, to []uint16, toStride int, pred []int16) {
	subX, subY := t.sub(plane)
	round := t.firstRound()
	most := int32(1)<<t.seq.depth - 1
	p := &by.p
	var middle [15 * 8]int32
	for i := 0; i < h; i += 8 {
		for j := 0; j < w; j += 8 {
			srcX, srcY := (x+j+4)<<subX, (y+i+4)<<subY
			atX := (int(p[2])*srcX + int(p[3])*srcY + int(p[0])) >> subX
			atY := (int(p[4])*srcX + int(p[5])*srcY + int(p[1])) >> subY
			fx, fy := atX&(1<<gmBits-1), atY&(1<<gmBits-1)
			src, stride := t.window(from.planes[plane], from.strides[plane], lastX, lastY, atX>>gmBits-7, atY>>gmBits-7, 15, 15)
			for r := range 15 {
				line := src[r*stride:][:15]
				at := fx + s.alpha*-4 + s.beta*(r-7) + 512
				for c := range 8 {
					f, k := line[c:c+8:c+8], &warpedFilters[at>>10+64]
					v := int32(k[0])*int32(f[0]) + int32(k[1])*int32(f[1]) + int32(k[2])*int32(f[2]) + int32(k[3])*int32(f[3]) +
						int32(k[4])*int32(f[4]) + int32(k[5])*int32(f[5]) + int32(k[6])*int32(f[6]) + int32(k[7])*int32(f[7])
					middle[r*8+c] = (v + 1<<round>>1) >> round
					at += s.alpha
				}
			}
			add, shift := int32(1)<<(14-round)>>1, 14-round
			if pred != nil {
				add, shift = 64-bias<<7, 7
			}
			for r := range 8 {
				at := fy + s.gamma*-4 + s.delta*(r-4) + 512
				for c := range 8 {
					f, k := middle[r*8+c:][:57], &warpedFilters[at>>10+64]
					v := int32(k[0])*f[0] + int32(k[1])*f[8] + int32(k[2])*f[16] + int32(k[3])*f[24] +
						int32(k[4])*f[32] + int32(k[5])*f[40] + int32(k[6])*f[48] + int32(k[7])*f[56]
					v = (v + add) >> shift
					if pred != nil {
						pred[(i+r)*widest+j+c] = int16(v)
					} else {
						to[(i+r)*toStride+j+c] = uint16(max(0, min(v, most)))
					}
					at += s.gamma
				}
			}
		}
	}
}

// overlap blends in what the vectors of the blocks above and to the left would give (7.11.3.9).
func (t *tile) overlap(plane, w, h int) {
	subX, subY := t.sub(plane)
	row, col := int(t.row), int(t.col)
	stride := t.cur.strides[plane]
	size := subsampledSize[t.size][subX][subY]
	if t.above != nil && size >= block8x8 {
		high := min(h>>1, 32>>subY)
		mask := &obmcMasks[floorLog2(high)-1]
		for x, n := col, 0; n < min(4, int(miWidthLog2[t.size])) && x < min(t.h.miCols, col+t.w4); {
			b := t.grid[(row-1)*t.h.miCols+x|1]
			step := max(2, min(int(blockWide4[b.size]), 16))
			if !b.intra() {
				n++
				wide := min(w, step*4>>subX)
				px, py := x*4>>subX, row*4>>subY
				t.fetchPlain(plane, px, py, wide, high, b)
				for i := range high {
					m := uint32(mask[i])
					to, from := t.cur.planes[plane][(py+i)*stride+px:][:wide], t.lone[i*widest:][:wide]
					for j, v := range from {
						to[j] = uint16((m*uint32(to[j]) + (64-m)*uint32(v) + 32) >> 6)
					}
				}
			}
			x += step
		}
	}
	if t.left == nil {
		return
	}
	wide := min(w>>1, 32>>subX)
	mask := obmcMasks[floorLog2(wide)-1][:wide]
	for y, n := row, 0; n < min(4, int(miHeightLog2[t.size])) && y < min(t.h.miRows, row+t.h4); {
		b := t.grid[(y|1)*t.h.miCols+col-1]
		step := max(2, min(int(blockHigh4[b.size]), 16))
		if !b.intra() {
			n++
			high := min(h, step*4>>subY)
			px, py := col*4>>subX, y*4>>subY
			t.fetchPlain(plane, px, py, wide, high, b)
			for i := range high {
				to, from := t.cur.planes[plane][(py+i)*stride+px:][:wide], t.lone[i*widest:][:wide]
				for j, v := range from {
					m := uint32(mask[j])
					to[j] = uint16((m*uint32(to[j]) + (64-m)*uint32(v) + 32) >> 6)
				}
			}
		}
		y += step
	}
}

// fetchPlain predicts from a neighbor's first vector, never warped.
func (t *tile) fetchPlain(plane, x, y, w, h int, b *block) {
	mode, motion := t.mode, t.motion
	t.mode, t.motion = newmv, motionSimple
	t.fetch(plane, 0, x, y, w, h, b, t.lone[:], widest, nil)
	t.mode, t.motion = mode, motion
}

// maskAt is the first prediction's share of a sample, in 64ths. Masks are of luma samples
// unless they were made for the plane.
func (t *tile) maskAt(plane, y, x int, own bool) int32 {
	subX, subY := t.sub(plane)
	switch {
	case own || subX == 0:
		return int32(t.mask[y*widest+x])
	case subY == 0:
		m := t.mask[y*widest+2*x:][:2]
		return (int32(m[0]) + int32(m[1]) + 1) >> 1
	}
	m := t.mask[2*y*widest+2*x:][:widest+2]
	return (int32(m[0]) + int32(m[1]) + int32(m[widest]) + int32(m[widest+1]) + 2) >> 2
}

// wedges are the masks of 7.11.3.11 by block size, sign and index.
var wedges = sync.OnceValue(func() *[22][2][16][]uint8 {
	const side = 64
	var master [6][side][side]uint8
	const horizontal, vertical, oblique27, oblique63, oblique117, oblique153 = 0, 1, 2, 3, 4, 5
	for j := range side {
		shift := side / 4
		for i := 0; i < side; i += 2 {
			master[oblique63][i][j] = wedgeMasterObliqueEven[max(0, min(j-shift, side-1))]
			shift--
			master[oblique63][i+1][j] = wedgeMasterObliqueOdd[max(0, min(j-shift, side-1))]
			master[vertical][i][j] = wedgeMasterVertical[j]
			master[vertical][i+1][j] = wedgeMasterVertical[j]
		}
	}
	for i := range side {
		for j := range side {
			m := master[oblique63][i][j]
			master[oblique27][j][i] = m
			master[oblique117][i][side-1-j] = 64 - m
			master[oblique153][side-1-j][i] = 64 - m
			master[horizontal][j][i] = master[vertical][i][j]
		}
	}
	all := new([22][2][16][]uint8)
	for size := range all {
		if wedgeBits[size] == 0 {
			continue
		}
		w, h := int(blockWide4[size])*4, int(blockHigh4[size])*4
		shape := 2
		if h > w {
			shape = 0
		} else if h < w {
			shape = 1
		}
		for index, code := range wedgeCodebook[shape] {
			from := &master[code[0]]
			atX, atY := side/2-int(code[1])*w>>3, side/2-int(code[2])*h>>3
			sum := 0
			for i := range w {
				sum += int(from[atY][atX+i])
			}
			for i := 1; i < h; i++ {
				sum += int(from[atY+i][atX])
			}
			flip := toInt((sum+(w+h-1)/2)/(w+h-1) < 32)
			one, two := make([]uint8, w*h), make([]uint8, w*h)
			for i := range h {
				for j := range w {
					m := from[atY+i][atX+j]
					one[i*w+j], two[i*w+j] = m, 64-m
				}
			}
			all[size][flip][index], all[size][1-flip][index] = one, two
		}
	}
	return all
})

func (t *tile) wedgeMask(w, h int) {
	from := wedges()[t.size][t.wedgeSign][t.wedgeIndex]
	for i := range h {
		copy(t.mask[i*widest:][:w], from[i*w:])
	}
}

// differenceMask favors one prediction where the two differ (7.11.3.12).
func (t *tile) differenceMask(w, h, shift int) {
	round := int32(1) << shift >> 1
	for i := range h {
		row, a, b := t.mask[i*widest:][:w], t.preds[0][i*widest:][:w], t.preds[1][i*widest:][:w]
		for j, v := range a {
			d := int32(v) - int32(b[j])
			m := min(38+(max(d, -d)+round)>>shift>>4, 64)
			if t.maskInverse {
				m = 64 - m
			}
			row[j] = uint8(m)
		}
	}
}

// fadeMask fades an intra prediction out away from where it came from (7.11.3.13).
func (t *tile) fadeMask(w, h int) {
	step := widest / max(w, h)
	for i := range h {
		row := t.mask[i*widest:][:w]
		for j := range row {
			switch t.interintra {
			case vPred:
				row[j] = iiWeights1d[i*step]
			case hPred:
				row[j] = iiWeights1d[j*step]
			case smoothPred:
				row[j] = iiWeights1d[min(i, j)*step]
			default:
				row[j] = 32
			}
		}
	}
}

// distanceWeights are for a picture between two others, by how far each is (7.11.3.15).
func (t *tile) distanceWeights(b *block) (int32, int32) {
	away := func(ref int8) int { return min(abs(t.seq.distance(t.h.hints[ref], t.h.orderHint)), 31) }
	d0, d1 := away(b.refs[1]), away(b.refs[0])
	order := toInt(d0 <= d1)
	i := 0
	if d0 == 0 || d1 == 0 {
		i = 3
	}
	for ; i < 3; i++ {
		c0, c1 := d0*int(quantDistWeight[i][order]), d1*int(quantDistWeight[i][1-order])
		if order == 1 && c0 > c1 || order == 0 && c0 < c1 {
			break
		}
	}
	return int32(quantDistLookup[i][order]), int32(quantDistLookup[i][1-order])
}
