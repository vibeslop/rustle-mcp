package hevc

// residual reads a transform block's coefficients (7.3.8.11) and adds what they stand for to
// the picture (8.6.2). x and y are in the plane's samples.
func (c *coder) residual(plane, x, y, log, mode int) {
	u := &c.unit
	color := one(plane > 0)
	skipped := false
	if c.s.transformSkip && !u.bypass && log <= c.s.logSkip {
		skipped = c.Bin(atTransformSkip+color) != 0
	}

	// Where the last coefficient is.
	offset, shift := 3*(log-2)+(log-1)>>2, (log+1)>>2
	if color == 1 {
		offset, shift = 15, log-2
	}
	lastX, lastY := 0, 0
	for lastX < 2*log-1 && c.Bin(atLastX+offset+lastX>>shift) != 0 {
		lastX++
	}
	for lastY < 2*log-1 && c.Bin(atLastY+offset+lastY>>shift) != 0 {
		lastY++
	}
	if lastX > 3 {
		n := lastX>>1 - 1
		lastX = (2+lastX&1)<<n + int(c.Bits(n))
	}
	if lastY > 3 {
		n := lastY>>1 - 1
		lastY = (2+lastY&1)<<n + int(c.Bits(n))
	}
	order := 0
	if u.intra && (log == 2 || log == 3 && (color == 0 || c.chroma == 3)) {
		if mode >= 6 && mode <= 14 {
			order = 2
			lastX, lastY = lastY, lastX
		} else if mode >= 22 && mode <= 30 {
			order = 1
		}
	}
	blocks, places := &scans[order][log-2], &scans[order][2]
	block, place := 0, 0
	for want := uint8(lastX>>2 | lastY>>2<<4); blocks[block] != want; {
		block++
	}
	for want := uint8(lastX&3 | lastY&3<<4); places[place] != want; {
		place++
	}

	// The quantizer: a coefficient is level*by[place]*scale, rounded down by down bits.
	qp := c.planeQP[plane]
	down := c.depth[plane] + log - 5
	scale := levelScale[qp%6] << (qp / 6)
	var by []uint8
	if c.scaled && !(skipped && log > 2) {
		by = c.s.scaling[log-2][plane+3*one(!u.intra)]
	} else {
		scale *= 16
	}
	round := 1 << (down - 1)

	size := 1 << log
	out := c.coefficients[:size*size]
	var coded [8 + 1]uint16 // which 4x4 blocks have any, a bit each, by row
	hide := c.s.hideSigns && !u.bypass
	significant := atSignificant
	greater := atGreater1
	if color == 1 {
		significant += 27
		greater += 16
	}
	ones := 1 // greater1Ctx
	maxX, maxY := 0, 0
	for i := block; i >= 0; i-- {
		at := blocks[i]
		bx, by4 := int(at&15), int(at>>4)
		near := int(coded[by4]>>(bx+1)&1 | coded[by4+1]>>bx&1<<1)
		var found [16]uint8
		n := 0
		start := 15
		infer := false
		if i == block {
			found[0], n = uint8(place), 1
			start = place - 1
			coded[by4] |= 1 << bx
		} else if i > 0 {
			if c.Bin(atCodedBlock+2*color+one(near != 0)) == 0 {
				continue
			}
			coded[by4] |= 1 << bx
			infer = true
		} else {
			coded[0] |= 1
		}
		// Which coefficients are not zero.
		if log == 2 {
			for k := start; k > 0; k-- {
				at := places[k]
				if c.Bin(significant+int(significantSmall[at>>4<<2|at&3])) != 0 {
					found[n&15] = uint8(k)
					n++
				}
			}
		} else {
			contexts := &significantIn[near]
			base := significant
			switch {
			case color == 1 && log == 3:
				base += 9
			case color == 1:
				base += 12
			default:
				if i > 0 {
					base += 3
				}
				if log > 3 {
					base += 21
				} else if order == 0 {
					base += 9
				} else {
					base += 15
				}
			}
			for k := start; k > 0; k-- {
				at := places[k]
				if c.Bin(base+int(contexts[at>>4<<2|at&3])) != 0 {
					found[n&15] = uint8(k)
					n++
				}
			}
			if start >= 0 && !(infer && n == 0) {
				context := base + int(contexts[0])
				if i == 0 {
					context = significant
				}
				if c.Bin(context) != 0 {
					found[n&15] = 0
					n++
				}
				start = -1
			}
		}
		if start >= 0 {
			if infer && n == 0 {
				n = 1 // found[0] is already the first place
			} else if c.Bin(significant) != 0 {
				found[n&15] = 0
				n++
			}
		}
		if n == 0 {
			continue
		}

		// How large they are.
		var levels [16]int32
		set := 0
		if i > 0 && color == 0 {
			set = 2
		}
		if i != block && ones == 0 {
			set++
		}
		ones = 1
		first := -1
		for k := range min(n, 8) {
			levels[k] = 1
			if c.Bin(greater+set*4+ones) != 0 {
				levels[k] = 2
				ones = 0
				if first < 0 {
					first = k
				}
			} else if ones > 0 && ones < 3 {
				ones++
			}
		}
		if first >= 0 && c.Bin(atGreater2+4*color+set) != 0 {
			levels[first] = 3
		}
		hidden := hide && int(found[0])-int(found[n-1]) > 3
		count := n - one(hidden)
		signs := c.Bits(count) << (32 - count)
		rice, sum := 0, int32(0)
		for k := range n {
			level, most := int32(1), int32(1) // most is as far as the flags count
			if k < 8 {
				level, most = levels[k], 2
				if k == first {
					most = 3
				}
			}
			if level == most {
				level += c.remaining(rice)
				if level > 3<<rice {
					rice = min(rice+1, 4)
				}
			}
			sum += level
			if signs>>(31-k)&1 != 0 {
				level = -level
			}
			if hidden && k == n-1 && sum&1 != 0 {
				level = -level
			}
			at := places[found[k]&15]
			px, py := bx<<2|int(at&3), by4<<2|int(at>>4)
			to := py<<log | px
			if u.bypass {
				out[to] = int16(level)
			} else {
				v := int(int16(level)) * scale
				if by != nil {
					v *= int(by[to])
				}
				out[to] = int16(min(max((v+round)>>down, -32768), 32767))
			}
		}
		maxX, maxY = max(maxX, bx<<2|3), max(maxY, by4<<2|3)
	}

	residue := c.residue[:size*size]
	switch {
	case u.bypass:
		for i, v := range out {
			residue[i] = int32(v)
		}
	case skipped:
		up, down := 5+log, 20-c.depth[plane]
		for i, v := range out {
			residue[i] = (int32(v)<<up + 1<<(down-1)) >> down
		}
	case u.intra && log == 2 && plane == 0:
		inverseSine(residue, out, 20-c.depth[plane])
	default:
		inverse(residue, out, c.work[:], log, maxX, maxY, 20-c.depth[plane])
	}
	for row := 0; row <= maxY; row++ {
		clear(out[row<<log:][:maxX+1])
	}
	stride := c.p.strides[plane]
	add(c.p.planes[plane][y*stride+x:], stride, residue, size, int32(1)<<c.depth[plane]-1)
}

// remaining is coeff_abs_level_remaining (9.3.3.11).
func (c *coder) remaining(rice int) int32 {
	prefix := 0
	for prefix < 32 && c.Bypass() != 0 {
		prefix++
	}
	if prefix <= 3 {
		return int32(prefix<<rice) + int32(c.Bits(rice))
	}
	n := min(prefix-3+rice, 31)
	return int32((1<<(prefix-3)+3-1)<<rice) + int32(c.Bits(n))
}

// add puts a residue on top of a prediction.
func add(to []uint16, stride int, residue []int32, size int, most int32) {
	for range size {
		row, from := to[:size], residue[:size]
		for i, v := range from {
			v += int32(row[i])
			if uint32(v) > uint32(most) {
				v = most &^ (v >> 31)
			}
			row[i] = uint16(v)
		}
		residue = residue[size:]
		if len(to) > stride {
			to = to[stride:]
		}
	}
}

// inverseSine is the transform of 4x4 intra luma (8.6.4.2, trType 1).
func inverseSine(to []int32, from []int16, down int) {
	var middle [16]int32
	round := int32(1) << (down - 1)
	for i := range 4 {
		a, b, c, d := int32(from[i]), int32(from[4+i]), int32(from[8+i]), int32(from[12+i])
		middle[i] = clip16((29*a + 74*b + 84*c + 55*d + 64) >> 7)
		middle[4+i] = clip16((55*a + 74*b - 29*c - 84*d + 64) >> 7)
		middle[8+i] = clip16((74*a - 74*c + 74*d + 64) >> 7)
		middle[12+i] = clip16((84*a - 74*b + 55*c - 29*d + 64) >> 7)
	}
	for i := range 4 {
		a, b, c, d := middle[i*4], middle[i*4+1], middle[i*4+2], middle[i*4+3]
		to[i*4] = (29*a + 74*b + 84*c + 55*d + round) >> down
		to[i*4+1] = (55*a + 74*b - 29*c - 84*d + round) >> down
		to[i*4+2] = (74*a - 74*c + 74*d + round) >> down
		to[i*4+3] = (84*a - 74*b + 55*c - 29*d + round) >> down
	}
}

func clip16(v int32) int32 { return min(max(v, -32768), 32767) }

// inverse is the inverse cosine transform. Nothing lies right of maxX or below maxY.
func inverse(to []int32, from []int16, work []int32, log, maxX, maxY, down int) {
	n := 1 << log
	round := int32(1) << (down - 1)
	if maxX|maxY == 3 && only(from, log) {
		v := (64*((64*int32(from[0])+64)>>7) + round) >> down
		for i := range to {
			to[i] = v
		}
		return
	}
	var in, out [32]int32
	work = work[:n*n]
	for x := 0; x <= maxX; x++ {
		for y := 0; y <= maxY; y++ {
			in[y] = int32(from[y<<log|x])
		}
		inverse1(&out, &in, log, maxY)
		for y := range n {
			work[y<<log|x] = clip16((out[y] + 64) >> 7)
		}
	}
	for y := range n {
		copy(in[:maxX+1], work[y<<log:])
		inverse1(&out, &in, log, maxX)
		row := to[y<<log:][:n]
		for x := range row {
			row[x] = (out[x] + round) >> down
		}
	}
}

// only is whether there is nothing but the average, as is common.
func only(from []int16, log int) bool {
	for y := range 4 {
		for x, v := range from[y<<log:][:4] {
			if v != 0 && x|y != 0 {
				return false
			}
		}
	}
	return true
}

// inverse1 transforms one row or column, of which in[last+1:] is zero.
func inverse1(out, in *[32]int32, log, last int) {
	var even, sums [16]int32
	n := 1 << log
	if log == 2 {
		a, b := 64*(in[0]+in[2]), 64*(in[0]-in[2])
		c, d := 83*in[1]+36*in[3], 36*in[1]-83*in[3]
		out[0], out[1], out[2], out[3] = a+c, b+d, b-d, a-c
		return
	}
	// The halves: what even frequencies give, transformed in turn, and odd ones.
	step := 32 >> log
	half := n / 2
	for k := 1; k <= last; k += 2 {
		v := in[k]
		if v == 0 {
			continue
		}
		row := &basis[k*step]
		for i := range sums[:half] {
			sums[i] += v * row[i]
		}
	}
	var evens, evened [32]int32
	for k := 0; k <= last; k += 2 {
		evens[k/2] = in[k]
	}
	inverse1(&evened, &evens, log-1, last/2)
	copy(even[:half], evened[:half])
	for i := range half {
		out[i], out[n-1-i] = even[i]+sums[i], even[i]-sums[i]
	}
}
