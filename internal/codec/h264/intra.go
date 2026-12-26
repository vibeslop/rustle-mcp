package h264

// usable is whether samples of a neighbouring macroblock may be predicted from.
func (m *syntax) usable(i *info) bool {
	return i.slice != 0 && (!m.s.constrainedIntra || i.isIntra())
}

// rebuildSmall predicts and rebuilds the luma of an Intra_4x4 or Intra_8x8 macroblock.
func (m *macroblocks) rebuildSmall() {
	i, p := m.cur, m.p
	left, above, corner, right := m.usable(m.left), m.usable(m.above), m.usable(m.corner), m.usable(m.right)
	origin, stride := m.y*16*p.strideY+m.x*16, p.strideY
	if i.eights {
		for b := range 4 {
			x, y := b&1, b>>1
			hasLeft, hasAbove := left || x > 0, above || y > 0
			hasCorner := corner
			switch b {
			case 1:
				hasCorner = above
			case 2:
				hasCorner = left
			case 3:
				hasCorner = true
			}
			hasRight := [4]bool{above, right, true, false}[b]
			at := origin + y*8*stride + x*8
			predict8(p.y, at, stride, int(i.modes[y*8+x*2]), 128, hasLeft, hasAbove, hasCorner, hasRight)
			m.addEight(p.y[at:], stride, b)
		}
		return
	}
	for b, place := range zOrder {
		x, y := int(place&3), int(place>>2)
		hasLeft, hasAbove := left || x > 0, above || y > 0
		var hasRight bool
		switch {
		case y == 0 && x < 3:
			hasRight = above
		case y == 0:
			hasRight = right
		default:
			hasRight = x < 3 && blockAt[(y-1)*4+x+1] < uint8(b)
		}
		at := origin + y*4*stride + x*4
		predict4(p.y, at, stride, int(i.modes[place]), 128, hasLeft, hasAbove, hasRight)
		m.addBlock(p.y[at:], stride, b, i.counts[place])
	}
}

// sample is how samples are kept: bytes, or two for those deeper than 8 bits.
type sample interface{ byte | uint16 }

func three(a, b, c int) int { return (a + 2*b + c + 2) >> 2 }
func two(a, b int) int      { return (a + b + 1) >> 1 }

// predict4 predicts a 4x4 block from the samples around it (8.3.1.2). A stream that asks
// for samples there are none of gets gray ones, half of the range.
func predict4[S sample](plane []S, at, stride, mode, gray int, hasLeft, hasAbove, hasRight bool) {
	// e holds the samples around the block, from the bottom left (0) over the corner (4)
	// to the top right (12).
	var e [13]int
	for i := range e {
		e[i] = gray
	}
	if hasLeft {
		for y := range 4 {
			e[3-y] = int(plane[at+y*stride-1])
		}
	}
	if hasAbove {
		row := plane[at-stride:]
		for x := range 4 {
			e[5+x] = int(row[x])
		}
		for x := range 4 {
			if hasRight {
				e[9+x] = int(row[4+x])
			} else {
				e[9+x] = e[8]
			}
		}
	}
	if at-stride-1 >= 0 {
		e[4] = int(plane[at-stride-1])
	}
	to := plane[at : at+3*stride+4]
	set := func(x, y, v int) { to[y*stride+x] = S(v) }
	switch mode {
	case 0:
		for y := range 4 {
			for x := range 4 {
				set(x, y, e[5+x])
			}
		}
	case 1:
		for y := range 4 {
			for x := range 4 {
				set(x, y, e[3-y])
			}
		}
	case 2:
		a, l := e[5]+e[6]+e[7]+e[8], e[0]+e[1]+e[2]+e[3]
		v := gray
		switch {
		case hasLeft && hasAbove:
			v = (a + l + 4) >> 3
		case hasLeft:
			v = (l + 2) >> 2
		case hasAbove:
			v = (a + 2) >> 2
		}
		for y := range 4 {
			for x := range 4 {
				set(x, y, v)
			}
		}
	case 3:
		for y := range 4 {
			for x := range 4 {
				k := 5 + x + y
				set(x, y, three(e[k], e[k+1], e[min(k+2, 12)]))
			}
		}
	case 4:
		for y := range 4 {
			for x := range 4 {
				k := 4 + x - y
				set(x, y, three(e[k-1], e[k], e[k+1]))
			}
		}
	default:
		slanted(set, func(i int) int { return e[i] }, 4, mode)
	}
}

// slanted is the four steeper directions, for blocks of size samples (8.3.1.2.6 on, and
// 8.3.2.2.7 on). e gives the samples around the block, from the bottom left over the corner
// (at size) to the top right.
func slanted(set func(x, y, v int), e func(i int) int, size, mode int) {
	c := size
	for y := range size {
		for x := range size {
			v := 0
			switch mode {
			case 5: // vertical, to the right
				k := 2*x - y
				i := c + x - y>>1
				switch {
				case k >= 0 && k&1 == 0:
					v = two(e(i), e(i+1))
				case k >= 0:
					v = three(e(i-1), e(i), e(i+1))
				case k == -1:
					v = three(e(c-1), e(c), e(c+1))
				default:
					j := c - (y - 2*x)
					v = three(e(j), e(j+1), e(j+2))
				}
			case 6: // horizontal, downwards
				k := 2*y - x
				i := c - y + x>>1
				switch {
				case k >= 0 && k&1 == 0:
					v = two(e(i), e(i-1))
				case k >= 0:
					v = three(e(i+1), e(i), e(i-1))
				case k == -1:
					v = three(e(c-1), e(c), e(c+1))
				default:
					j := c + (x - 2*y)
					v = three(e(j), e(j-1), e(j-2))
				}
			case 7: // vertical, to the left
				i := c + 1 + x + y>>1
				if y&1 == 0 {
					v = two(e(i), e(i+1))
				} else {
					v = three(e(i), e(i+1), e(i+2))
				}
			case 8: // horizontal, upwards
				k := x + 2*y
				last := 2*size - 3
				i := c - 1 - y - x>>1
				switch {
				case k > last:
					v = e(0)
				case k == last:
					v = three(e(1), e(0), e(0))
				case k&1 == 0:
					v = two(e(i), e(i-1))
				default:
					v = three(e(i), e(i-1), e(i-2))
				}
			}
			set(x, y, v)
		}
	}
}

// predict8 predicts an 8x8 block, from neighbours that are smoothed first (8.3.2.2).
func predict8[S sample](plane []S, at, stride, mode, gray int, hasLeft, hasAbove, hasCorner, hasRight bool) {
	var raw, e [25]int
	for i := range raw {
		raw[i] = gray
	}
	if hasLeft {
		for y := range 8 {
			raw[7-y] = int(plane[at+y*stride-1])
		}
	}
	if hasCorner {
		raw[8] = int(plane[at-stride-1])
	}
	if hasAbove {
		row := plane[at-stride:]
		for x := range 8 {
			raw[9+x] = int(row[x])
		}
		for x := range 8 {
			if hasRight {
				raw[17+x] = int(row[8+x])
			} else {
				raw[17+x] = raw[16]
			}
		}
	}
	smooth := func(a, b, c int) int { return (a + 2*b + c + 2) >> 2 }
	e = raw
	if hasAbove {
		for i := 10; i < 24; i++ {
			e[i] = smooth(raw[i-1], raw[i], raw[i+1])
		}
		e[24] = smooth(raw[23], raw[24], raw[24])
		if hasCorner {
			e[9] = smooth(raw[8], raw[9], raw[10])
		} else {
			e[9] = smooth(raw[9], raw[9], raw[10])
		}
	}
	if hasLeft {
		for i := 1; i < 7; i++ {
			e[i] = smooth(raw[i-1], raw[i], raw[i+1])
		}
		e[0] = smooth(raw[0], raw[0], raw[1])
		if hasCorner {
			e[7] = smooth(raw[6], raw[7], raw[8])
		} else {
			e[7] = smooth(raw[6], raw[7], raw[7])
		}
	}
	if hasCorner {
		switch {
		case hasLeft && hasAbove:
			e[8] = smooth(raw[7], raw[8], raw[9])
		case hasAbove:
			e[8] = smooth(raw[8], raw[8], raw[9])
		case hasLeft:
			e[8] = smooth(raw[7], raw[8], raw[8])
		}
	}
	to := plane[at : at+7*stride+8]
	set := func(x, y, v int) { to[y*stride+x] = S(v) }
	switch mode {
	case 0:
		for x := range 8 {
			to[x] = S(e[9+x])
		}
		for y := 1; y < 8; y++ {
			copy(to[y*stride:][:8], to[:8])
		}
	case 1:
		for y := range 8 {
			fillWith(to[y*stride:][:8], S(e[7-y]))
		}
	case 2:
		a, l := 0, 0
		for i := range 8 {
			a, l = a+e[9+i], l+e[i]
		}
		v := gray
		switch {
		case hasLeft && hasAbove:
			v = (a + l + 8) >> 4
		case hasLeft:
			v = (l + 4) >> 3
		case hasAbove:
			v = (a + 4) >> 3
		}
		for y := range 8 {
			fillWith(to[y*stride:][:8], S(v))
		}
	case 3:
		for y := range 8 {
			for x := range 8 {
				k := 9 + x + y
				set(x, y, three(e[k], e[k+1], e[min(k+2, 24)]))
			}
		}
	case 4:
		for y := range 8 {
			for x := range 8 {
				k := 8 + x - y
				set(x, y, three(e[k-1], e[k], e[k+1]))
			}
		}
	default:
		slanted(set, func(i int) int { return e[i] }, 8, mode)
	}
}

// rebuild16 predicts and rebuilds the luma of an Intra_16x16 macroblock (8.3.3).
func (m *macroblocks) rebuild16(mode int) {
	p := m.p
	at, stride := m.y*16*p.strideY+m.x*16, p.strideY
	left, above := m.usable(m.left), m.usable(m.above)
	flatten(p.y, at, stride, 16, 16, mode, 128, left, above)
	m.addLuma()
}

// flatten predicts a whole block of a plane: 0 from above, 1 from the left, 2 their mean,
// 3 a slope through both.
func flatten[S sample](plane []S, at, stride, w, h, mode, gray int, left, above bool) {
	to := plane[at : at+(h-1)*stride+w]
	switch mode {
	case 0:
		if !above {
			break
		}
		row := plane[at-stride:][:w]
		for y := range h {
			copy(to[y*stride:][:w], row)
		}
		return
	case 1:
		if !left {
			break
		}
		for y := range h {
			fillWith(to[y*stride:][:w], plane[at+y*stride-1])
		}
		return
	case 3:
		if left && above && at-stride-1 >= 0 {
			slope(plane, at, stride, w, h, gray)
			return
		}
	}
	sum, count := 0, 0
	if above {
		for _, v := range plane[at-stride:][:w] {
			sum += int(v)
		}
		count += w
	}
	if left {
		for y := range h {
			sum += int(plane[at+y*stride-1])
		}
		count += h
	}
	v := gray
	if count > 0 {
		v = (sum + count/2) / count
	}
	for y := range h {
		fillWith(to[y*stride:][:w], S(v))
	}
}

func slope[S sample](plane []S, at, stride, w, h, gray int) {
	// steep is how fast samples change along a side.
	steep := func(side int, sample func(i int) int) int {
		half, sum := side/2, 0
		for i := 1; i <= half; i++ {
			sum += i * (sample(half-1+i) - sample(half-1-i))
		}
		if side == 16 {
			return (5*sum + 32) >> 6
		}
		return (34*sum + 32) >> 6
	}
	b := steep(w, func(i int) int { return int(plane[at-stride+i]) })
	c := steep(h, func(i int) int { return int(plane[at+i*stride-1]) })
	a := 16 * (int(plane[at+(h-1)*stride-1]) + int(plane[at-stride+w-1]))
	for y := range h {
		row := plane[at+y*stride:][:w]
		value := a + b*(1-w/2) + c*(y+1-h/2) + 16
		for x := range row {
			row[x] = S(min(max(value>>5, 0), 2*gray-1))
			value += b
		}
	}
}

// predictChroma predicts both chroma planes (8.3.4).
func (m *macroblocks) predictChroma(mode int) {
	p, stride := m.p, m.p.strideC
	at := m.y*8*stride + m.x*8
	left, above := m.usable(m.left), m.usable(m.above)
	for _, plane := range [2][]byte{p.u, p.v} {
		if mode != 0 {
			flatten(plane, at, stride, 8, 8, [4]int{2, 1, 0, 3}[mode], 128, left, above)
			continue
		}
		// Each quarter has its own mean. The off-diagonal ones look one way first.
		for b := range 4 {
			x, y := b&1*4, b>>1*4
			sums, has := [2]int{}, [2]bool{left, above}
			for i := range 4 {
				if left {
					sums[0] += int(plane[at+(y+i)*stride-1])
				}
				if above {
					sums[1] += int(plane[at-stride+x+i])
				}
			}
			if left && above && x != y {
				has[one(x == 0)] = false
			}
			v := 128
			switch {
			case has[0] && has[1]:
				v = (sums[0] + sums[1] + 4) >> 3
			case has[0]:
				v = (sums[0] + 2) >> 2
			case has[1]:
				v = (sums[1] + 2) >> 2
			}
			for i := range 4 {
				fillWith(plane[at+(y+i)*stride+x:][:4], byte(v))
			}
		}
	}
}
