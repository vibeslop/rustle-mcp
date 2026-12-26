package av1

// Prediction from the samples around a block (7.11.2, 7.11.4 and 7.11.5).

// around is which samples next to a block are there to predict from.
type around struct{ above, left, aboveRight, belowLeft bool }

func (t *tile) aboveLeft(plane, x, y int) around {
	subX, subY := t.sub(plane)
	above, left := t.above != nil, t.left != nil
	if plane > 0 {
		above, left = t.aboveChroma, t.leftChroma
	}
	return around{above: above || y > int(t.row)>>subY, left: left || x > int(t.col)>>subX}
}

const edgeStart = 16 // where the first sample of an edge is, after the corner

// predictor is what predictions are worked out in.
type predictor struct {
	edgeAbove, edgeLeft [edgeStart + 2*128 + 32]uint16
	inters
}

// predictIntra predicts a block at x, y of a plane.
func (t *tile) predictIntra(plane, x, y, mode, wLog, hLog int, have around) {
	w, h := 1<<wLog, 1<<hLog
	subX, subY := t.sub(plane)
	maxX, maxY := t.h.miCols*4>>subX, t.h.miRows*4>>subY
	stride := t.cur.strides[plane]
	samples := t.cur.planes[plane]
	at := y*stride + x
	to := samples[at:]
	middle := uint16(1) << (t.seq.depth - 1)
	above, left := t.edgeAbove[edgeStart:], t.edgeLeft[edgeStart:]
	directional := mode >= vPred && mode <= d67Pred
	filtered := plane == 0 && t.filterMode >= 0 && !t.inter

	// Only slanted directions look past the block's own width and height.
	longX, longY := w, h
	if directional {
		angle := t.angleOf(plane)
		if mode != vPred || angle != 0 {
			longX += h
		}
		if mode != hPred || angle != 0 {
			longY += w
		}
	}
	switch {
	case have.above:
		limit := x + w
		if have.aboveRight {
			limit += w
		}
		limit = min(limit, maxX, x+longX)
		row := samples[at-stride:]
		copy(above[:longX], row[:limit-x])
		last := row[limit-x-1]
		for i := limit - x; i < longX; i++ {
			above[i] = last
		}
	case have.left:
		fill16(above[:longX], samples[at-1])
	default:
		fill16(above[:longX], middle-1)
	}
	switch {
	case have.left:
		limit := y + h
		if have.belowLeft {
			limit += h
		}
		limit = min(limit, maxY, y+longY)
		k := at - 1
		for i := range limit - y {
			left[i] = samples[k]
			k += stride
		}
		last := left[limit-y-1]
		for i := limit - y; i < longY; i++ {
			left[i] = last
		}
	case have.above:
		fill16(left[:longY], samples[at-stride])
	default:
		fill16(left[:longY], middle+1)
	}
	corner := middle
	switch {
	case have.above && have.left:
		corner = samples[at-stride-1]
	case have.above:
		corner = samples[at-stride]
	case have.left:
		corner = samples[at-1]
	}
	t.edgeAbove[edgeStart-1], t.edgeLeft[edgeStart-1] = corner, corner

	switch {
	case filtered:
		t.predictFiltered(to, stride, w, h)
	case directional:
		t.predictDirection(to, stride, plane, x, y, mode, w, h, maxX, maxY, have)
	case mode == dcPred:
		sum, count := 0, 0
		if have.above || !have.left && !have.above {
			for _, v := range above[:w] {
				sum += int(v)
			}
			count += w
		}
		if have.left {
			for _, v := range left[:h] {
				sum += int(v)
			}
			count += h
		}
		v := uint16((sum + count>>1) / count)
		if !have.left && !have.above {
			v = middle
		}
		for i := range h {
			fill16(to[i*stride:][:w], v)
		}
	case mode == paethPred:
		c := int32(corner)
		for i := range h {
			row, a := to[i*stride:][:w], above[:w]
			l := int32(left[i])
			for j, v := range a {
				v := int32(v)
				byLeft, byTop, byCorner := v-c, l-c, v+l-2*c
				byLeft = max(byLeft, -byLeft)
				byTop = max(byTop, -byTop)
				byCorner = max(byCorner, -byCorner)
				switch {
				case byLeft <= byTop && byLeft <= byCorner:
					row[j] = uint16(l)
				case byTop <= byCorner:
					row[j] = uint16(v)
				default:
					row[j] = uint16(c)
				}
			}
		}
	default:
		across, down := &smoothWeights[wLog-2], &smoothWeights[hLog-2]
		end, bottom := int32(above[w-1]), int32(left[h-1])
		for i := range h {
			row, a, weights := to[i*stride:][:w], above[:w], across[:w]
			l, wy := int32(left[i]), int32(down[i])
			switch mode {
			case smoothPred:
				base := (256-wy)*bottom + 256*end + 256
				for j, v := range a {
					row[j] = uint16((base + wy*int32(v) + int32(weights[j])*(l-end)) >> 9)
				}
			case smoothVPred:
				base := (256-wy)*bottom + 128
				for j, v := range a {
					row[j] = uint16((base + wy*int32(v)) >> 8)
				}
			default:
				for j := range row {
					row[j] = uint16((256*end + int32(weights[j])*(l-end) + 128) >> 8)
				}
			}
		}
	}
}

func fill16(s []uint16, v uint16) {
	for i := range s {
		s[i] = v
	}
}

func (t *tile) angleOf(plane int) int {
	if t.interintra >= 0 {
		return 0
	}
	if plane == 0 {
		return t.angleY
	}
	return t.angleUV
}

// predictFiltered works out 4x2 samples at a time from the seven around them (7.11.2.3).
func (t *tile) predictFiltered(to []uint16, stride, w, h int) {
	above, left := t.edgeAbove[edgeStart-1:], t.edgeLeft[edgeStart-1:]
	most := int32(1)<<t.seq.depth - 1
	taps := &intraFilterTaps[t.filterMode]
	var p [7]int32
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 4 {
			for i := range 5 {
				switch {
				case y == 0:
					p[i] = int32(above[x+i])
				case x == 0 && i == 0:
					p[i] = int32(left[y])
				default:
					p[i] = int32(to[(y-1)*stride+x+i-1])
				}
			}
			for i := range 2 {
				if x == 0 {
					p[5+i] = int32(left[y+i+1])
				} else {
					p[5+i] = int32(to[(y+i)*stride+x-1])
				}
			}
			for i := range 8 {
				sum := int32(0)
				for k, v := range p {
					sum += int32(taps[i][k]) * v
				}
				if sum < 0 {
					sum = 0
				}
				to[(y+i>>2)*stride+x+i&3] = uint16(min((sum+8)>>4, most))
			}
		}
	}
}

// smoothAround is whether a block next to this one was predicted smoothly (7.11.2.8).
func (t *tile) smoothAround(plane int) bool {
	smooth := func(b *block) bool {
		if b == nil {
			return false
		}
		mode := b.mode
		if plane > 0 {
			if b.refs[0] > intraFrame {
				return false
			}
			mode = b.uvMode
		}
		return mode == smoothPred || mode == smoothVPred || mode == smoothHPred
	}
	if plane == 0 {
		return smooth(t.above) || smooth(t.left)
	}
	r, c := int(t.row), int(t.col)
	subX, subY := t.seq.subX == 1, t.seq.subY == 1
	if t.aboveChroma {
		y, x := r-1, c
		if subX && c&1 == 0 {
			x++
		}
		if subY && r&1 == 1 {
			y--
		}
		if smooth(t.at(y, x)) {
			return true
		}
	}
	if t.leftChroma {
		y, x := r, c-1
		if subX && c&1 == 1 {
			x--
		}
		if subY && r&1 == 0 {
			y++
		}
		return smooth(t.at(y, x))
	}
	return false
}

// predictDirection continues the edges at an angle (7.11.2.4).
func (t *tile) predictDirection(to []uint16, stride, plane, x, y, mode, w, h, maxX, maxY int, have around) {
	angle := int(modeToAngle[mode]) + t.angleOf(plane)*3
	above, left := t.edgeAbove[:], t.edgeLeft[:]
	if angle == 90 {
		for i := range h {
			copy(to[i*stride:][:w], above[edgeStart:])
		}
		return
	}
	if angle == 180 {
		for i := range h {
			fill16(to[i*stride:][:w], left[edgeStart+i])
		}
		return
	}
	most := int32(1)<<t.seq.depth - 1
	upAbove, upLeft := 0, 0
	if t.seq.edgeFilter {
		soft := t.smoothAround(plane)
		if angle > 90 && angle < 180 && w+h >= 24 {
			c := uint16((int(left[edgeStart])*5 + int(above[edgeStart-1])*6 + int(above[edgeStart])*5 + 8) >> 4)
			above[edgeStart-1], left[edgeStart-1] = c, c
		}
		past := func(yes bool, n int) int {
			if yes {
				return n
			}
			return 0
		}
		if have.above {
			t.soften(above[edgeStart-1:], min(w, maxX-x)+past(angle < 90, h)+1, softness(w+h, abs(angle-90), soft))
		}
		if have.left {
			t.soften(left[edgeStart-1:], min(h, maxY-y)+past(angle > 180, w)+1, softness(w+h, abs(angle-180), soft))
		}
		if doubled(w+h, abs(angle-90), soft) {
			upAbove = 1
			double(above, w+past(angle < 90, h), most)
		}
		if doubled(w+h, abs(angle-180), soft) {
			upLeft = 1
			double(left, h+past(angle > 180, w), most)
		}
	}
	mix := func(edge []uint16, base, shift int) uint16 {
		return uint16((uint32(edge[base])*uint32(32-shift) + uint32(edge[base+1])*uint32(shift) + 16) >> 5)
	}
	switch {
	case angle < 90:
		dx := int(drIntraDerivative[angle])
		end := (w + h - 1) << upAbove
		edge := above[edgeStart:]
		for i := range h {
			row := to[i*stride:][:w]
			index := (i + 1) * dx
			base, shift := index>>(6-upAbove), index<<upAbove>>1&31
			if upAbove == 0 {
				n := max(0, min(w, end-base))
				a, b := edge[base:], edge[base+1:]
				if n > 0 {
					a, b = a[:n], b[:n]
				}
				for j := range row[:n] {
					row[j] = uint16((uint32(a[j])*uint32(32-shift) + uint32(b[j])*uint32(shift) + 16) >> 5)
				}
				fill16(row[n:], edge[end])
				continue
			}
			for j := range row {
				if b := base + j<<1; b < end {
					row[j] = mix(edge, b, shift)
				} else {
					row[j] = edge[end]
				}
			}
		}
	case angle > 180:
		dy := int(drIntraDerivative[270-angle])
		edge := left[edgeStart:]
		for j := range w {
			index := (j + 1) * dy
			base, shift := index>>(6-upLeft), index<<upLeft>>1&31
			for i := range h {
				to[i*stride+j] = mix(edge, base+i<<upLeft, shift)
			}
		}
	default:
		dx, dy := int(drIntraDerivative[180-angle]), int(drIntraDerivative[angle-90])
		for i := range h {
			row := to[i*stride:][:w]
			for j := range row {
				index := j<<6 - (i+1)*dx
				if base := index >> (6 - upAbove); base >= -1<<upAbove {
					row[j] = mix(above, edgeStart+base, index<<upAbove>>1&31)
					continue
				}
				index = i<<6 - (j+1)*dy
				row[j] = mix(left, edgeStart+index>>(6-upLeft), index<<upLeft>>1&31)
			}
		}
	}
}

// softness is how strongly an edge is filtered (7.11.2.9).
func softness(size, off int, soft bool) int {
	if soft {
		switch {
		case size <= 8:
			return toInt(off >= 40) + toInt(off >= 64)
		case size <= 16:
			return toInt(off >= 20) + toInt(off >= 48)
		case size <= 24:
			return 3 * toInt(off >= 4)
		}
		return 3
	}
	switch {
	case size <= 8:
		return toInt(off >= 56)
	case size <= 16:
		return toInt(off >= 40)
	case size <= 24:
		return toInt(off >= 8) + toInt(off >= 16) + toInt(off >= 32)
	case size <= 32:
		return 1 + toInt(off >= 4) + toInt(off >= 32)
	}
	return 3
}

// soften filters all but the first of an edge's samples (7.11.2.12).
func (t *tile) soften(edge []uint16, n, strength int) {
	if strength == 0 {
		return
	}
	var from [133]uint16
	copy(from[2:], edge[:n])
	from[0], from[1] = edge[0], edge[0]
	from[n+2], from[n+3] = edge[n-1], edge[n-1]
	k := &intraEdgeKernel[strength-1]
	for i := 1; i < n; i++ {
		f := from[i : i+5 : i+5]
		s := int(k[0])*(int(f[0])+int(f[4])) + int(k[1])*(int(f[1])+int(f[3])) + int(k[2])*int(f[2])
		edge[i] = uint16((s + 8) >> 4)
	}
}

func doubled(size, off int, soft bool) bool {
	return off > 0 && off < 40 && (size <= 8 || size <= 16 && !soft)
}

// double puts a sample between every two of an edge (7.11.2.11).
func double(edge []uint16, n int, most int32) {
	var from [40]int32
	for i, v := range edge[edgeStart-1:][:n+1] {
		from[i+1] = int32(v)
	}
	from[0], from[n+2] = from[1], from[n+1]
	edge[edgeStart-2] = uint16(from[0])
	for i := range n {
		s := (9*(from[i+1]+from[i+2]) - from[i] - from[i+3] + 8) >> 4
		edge[edgeStart+2*i-1] = uint16(max(0, min(s, most)))
		edge[edgeStart+2*i] = uint16(from[i+2])
	}
}

// predictPalette fills a block with the colors its map names (7.11.4).
func (t *tile) predictPalette(plane, x, y, w, h int) {
	subX, subY := t.sub(plane)
	colors := &t.colors[min(plane, 1)]
	palette := &t.palette[plane]
	stride := t.cur.strides[plane]
	inX, inY := x-int(t.col)>>subX*4, y-int(t.row)>>subY*4
	for i := range h {
		row := t.cur.planes[plane][(y+i)*stride+x:][:w]
		for j, c := range colors[(inY+i)*64+inX:][:w] {
			row[j] = palette[c&7]
		}
	}
}

// predictFromLuma adds the luma block's shape to a flat chroma block (7.11.5).
func (t *tile) predictFromLuma(plane, x, y, w, h int) {
	subX, subY := t.seq.subX, t.seq.subY
	stride, lumaStride := t.cur.strides[plane], t.cur.strides[0]
	luma := t.cur.planes[0]
	shape := &t.shape
	sum := 0
	shift := 3 - subX - subY
	for i := range h {
		atY := min((y+i)<<subY, t.lumaH-1<<subY)
		row := luma[atY*lumaStride:]
		for j := range w {
			atX := min((x+j)<<subX, t.lumaW-1<<subX)
			v := int(row[atX])
			if subX == 1 {
				v += int(row[atX+1])
				if subY == 1 {
					v += int(row[atX+lumaStride]) + int(row[atX+lumaStride+1])
				}
			}
			v <<= shift
			shape[i*32+j] = int16(v)
			sum += v
		}
	}
	mean := (sum + w*h/2) / (w * h)
	most := 1<<t.seq.depth - 1
	alpha := t.cfl[plane]
	for i := range h {
		row := t.cur.planes[plane][(y+i)*stride+x:][:w]
		for j, v := range row {
			row[j] = uint16(max(0, min(int(v)+round2Signed(alpha*(int(shape[i*32+j])-mean), 6), most)))
		}
	}
}
