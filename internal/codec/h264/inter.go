package h264

// How a macroblock or an 8x8 block is parted, and the lists its parts use: bit 0 for list
// 0, bit 1 for list 1.
type parting struct {
	wide, high uint8 // of a part, in 4x4 blocks
	uses       [2]uint8
}

var partsP = [5]parting{{4, 4, [2]uint8{1, 0}}, {4, 2, [2]uint8{1, 1}}, {2, 4, [2]uint8{1, 1}}, {2, 2, [2]uint8{}}, {2, 2, [2]uint8{}}}

var partsB = func() (t [23]parting) {
	t[1], t[2], t[3] = parting{4, 4, [2]uint8{1, 0}}, parting{4, 4, [2]uint8{2, 0}}, parting{4, 4, [2]uint8{3, 0}}
	for i, uses := range [9][2]uint8{{1, 1}, {2, 2}, {1, 2}, {2, 1}, {1, 3}, {2, 3}, {3, 1}, {3, 2}, {3, 3}} {
		t[4+2*i], t[5+2*i] = parting{4, 2, uses}, parting{2, 4, uses}
	}
	return t
}()

var smallP = [4]parting{{2, 2, [2]uint8{1}}, {2, 1, [2]uint8{1}}, {1, 2, [2]uint8{1}}, {1, 1, [2]uint8{1}}}

var smallB = [13]parting{{}, {2, 2, [2]uint8{1}}, {2, 2, [2]uint8{2}}, {2, 2, [2]uint8{3}}, {2, 1, [2]uint8{1}}, {1, 2, [2]uint8{1}},
	{2, 1, [2]uint8{2}}, {1, 2, [2]uint8{2}}, {2, 1, [2]uint8{3}}, {1, 2, [2]uint8{3}}, {1, 1, [2]uint8{1}}, {1, 1, [2]uint8{2}}, {1, 1, [2]uint8{3}}}

// inter reads and rebuilds an inter macroblock.
func (m *macroblocks) inter(kind int) error {
	i, s := m.cur, m.s
	m.p.intra[m.at] = false
	last := one(s.kind == sliceB)
	m.neighbours(0, last)
	eightsAllowed, err := m.readParts(kind, m.guess)
	if err != nil {
		return err
	}
	m.keep(last + 1)
	m.keepTurns()
	pattern, err := m.readPattern(false)
	if err != nil {
		return err
	}
	i.pattern = uint8(pattern)
	if pattern&15 != 0 && s.transform8x8 && eightsAllowed {
		i.eights = m.readEights()
	}
	if pattern != 0 {
		if err := m.readQP(); err != nil {
			return err
		}
	} else {
		m.turned = false
	}
	m.setQP(i, m.qp)
	if pattern != 0 {
		if err := m.residuals(); err != nil {
			return err
		}
	}
	m.compensate(m.move)
	if pattern != 0 {
		m.addLuma()
		m.addChroma()
	}
	return nil
}

// keepTurns stores the vectors' differences for the macroblocks after this.
func (m *syntax) keepTurns() {
	i := m.cur
	if !m.s.cabac {
		return
	}
	for l := range m.s.kind + 1 {
		for y := range 4 {
			copy(i.turns[l][y*4:y*4+4], m.turns[l][cacheStart+y*cacheWide:][:4])
		}
	}
	if i.guessed == 15 && i.kind == direct {
		i.turns = [2][16][2]uint8{}
	}
}

// readParts reads how an inter macroblock is parted and moves; guess derives the motion of parts
// that don't say. It reports whether the transform may be of 8x8.
func (m *syntax) readParts(kind int, guess func(which uint8)) (eightsAllowed bool, err error) {
	i, s := m.cur, m.s
	i.kind = inter
	for k := range i.modes {
		i.modes[k] = 2
	}
	last := one(s.kind == sliceB)
	eightsAllowed = true
	switch {
	case s.kind == sliceB && kind == 0:
		i.kind, i.guessed = direct, 15
		guess(15)
		eightsAllowed = s.direct8x8
	case s.kind == sliceP && kind >= 3 || s.kind == sliceB && kind == 22:
		var subs [4]parting
		for b := range subs {
			v := m.readSub()
			if s.kind == sliceP && v < 4 {
				subs[b] = smallP[v]
			} else if s.kind == sliceB && v < 13 {
				subs[b] = smallB[v]
			} else {
				return false, errSlice
			}
			if subs[b].wide == 0 {
				i.guessed |= 1 << b
				eightsAllowed = eightsAllowed && s.direct8x8
			} else if subs[b].wide*subs[b].high < 4 {
				eightsAllowed = false
			}
		}
		if i.guessed != 0 {
			guess(i.guessed)
		}
		for l := 0; l <= last; l++ {
			for b, part := range subs {
				if part.wide == 0 {
					continue
				}
				ref := int8(unused)
				if part.uses[0]>>l&1 != 0 {
					ref = 0
					if m.counts[l] > 1 && !(s.kind == sliceP && kind == 4) {
						if ref, err = m.readRef(l, b&1*2, b>>1*2); err != nil {
							return false, err
						}
					}
				}
				m.fillRefs(l, b&1*2, b>>1*2, 2, 2, ref)
			}
		}
		for l := 0; l <= last; l++ {
			for b, part := range subs {
				if part.wide == 0 {
					continue
				}
				if part.uses[0]>>l&1 == 0 {
					m.fill(l, b&1*2, b>>1*2, 2, 2, unused, motion{})
					m.fillTurns(l, b&1*2, b>>1*2, 2, 2, [2]uint8{})
					continue
				}
				ref := m.refs[l][cacheStart+b>>1*2*cacheWide+b&1*2]
				for y := 0; y < 2; y += int(part.high) {
					for x := 0; x < 2; x += int(part.wide) {
						m.readMotion(l, b&1*2+x, b>>1*2+y, int(part.wide), int(part.high), ref, m.predict(l, b&1*2+x, b>>1*2+y, int(part.wide), ref))
					}
				}
			}
		}
	default:
		part := partsP[min(kind, 4)]
		if s.kind == sliceB {
			part = partsB[kind]
		}
		w, h := int(part.wide), int(part.high)
		parts := 16 / (w * h)
		for l := 0; l <= last; l++ {
			for k := range parts {
				x, y := k*w&3, k*w>>2*h
				ref := int8(unused)
				if part.uses[k]>>l&1 != 0 {
					ref = 0
					if m.counts[l] > 1 {
						if ref, err = m.readRef(l, x, y); err != nil {
							return false, err
						}
					}
				}
				m.fillRefs(l, x, y, w, h, ref)
			}
		}
		for l := 0; l <= last; l++ {
			for k := range parts {
				x, y := k*w&3, k*w>>2*h
				if part.uses[k]>>l&1 == 0 {
					m.fill(l, x, y, w, h, unused, motion{})
					m.fillTurns(l, x, y, w, h, [2]uint8{})
					continue
				}
				ref := m.refs[l][cacheStart+y*cacheWide+x]
				at := cacheStart + y*cacheWide + x
				refs, mvs := &m.refs[l], &m.mvs[l]
				var v motion
				// Halves look at one neighbour first (8.4.1.3).
				switch {
				case w == 4 && h == 2 && y == 0 && refs[at-cacheWide] == ref:
					v = mvs[at-cacheWide]
				case w == 4 && h == 2 && y == 2 && refs[at-1] == ref:
					v = mvs[at-1]
				case w == 2 && x == 0 && refs[at-1] == ref:
					v = mvs[at-1]
				default:
					v = m.predict(l, x, y, w, ref)
					if w == 2 && x == 2 {
						c := at - cacheWide + 2
						if refs[c] == unknown {
							c = at - cacheWide - 1
						}
						if refs[c] == ref {
							v = mvs[c]
						}
					}
				}
				m.readMotion(l, x, y, w, h, ref, v)
			}
		}
	}
	return eightsAllowed, nil
}

func (m *syntax) readSub() int {
	if !m.s.cabac {
		return int(m.r.UE())
	}
	a := &m.a
	if m.s.kind == sliceP {
		switch {
		case a.Bin(21) != 0:
			return 0
		case a.Bin(22) == 0:
			return 1
		}
		return 3 - int(a.Bin(23))
	}
	if a.Bin(36) == 0 {
		return 0
	}
	if a.Bin(37) == 0 {
		return 1 + int(a.Bin(39))
	}
	kind := 3
	if a.Bin(38) != 0 {
		if a.Bin(39) != 0 {
			return 11 + int(a.Bin(39))
		}
		kind += 4
	}
	kind += 2 * int(a.Bin(39))
	return kind + int(a.Bin(39))
}

// readRef is ref_idx for the part at (x, y).
func (m *syntax) readRef(l, x, y int) (int8, error) {
	count := m.counts[l]
	if !m.s.cabac {
		v := 0
		if count == 2 {
			v = 1 - int(m.r.U(1))
		} else {
			v = int(m.r.UE())
		}
		if v >= count {
			return 0, errSlice
		}
		return int8(v), nil
	}
	at := cacheStart + y*cacheWide + x
	// Derived references count as 0.
	above := func(x, y int) bool {
		guessed := m.cur.guessed
		if x < 0 {
			guessed, x = m.guessedLeft, 3
		} else if y < 0 {
			guessed, y = m.above.guessed, 3
		}
		return guessed>>(y>>1*2+x>>1)&1 == 0
	}
	context := 0
	if m.refs[l][at-1] > 0 && above(x-1, y) {
		context++
	}
	if m.refs[l][at-cacheWide] > 0 && above(x, y-1) {
		context += 2
	}
	v := 0
	for m.a.Bin(54+context) != 0 {
		context = context>>2 + 4
		if v++; v >= count {
			return 0, errSlice
		}
	}
	return int8(v), nil
}

func (m *syntax) fillTurns(l, x, y, w, h int, v [2]uint8) {
	for at := cacheStart + y*cacheWide + x; h > 0; h, at = h-1, at+cacheWide {
		for k := at; k < at+w; k++ {
			m.turns[l][k] = v
		}
	}
}

// readMotion reads a part's vector, coded as the difference from the predicted v.
func (m *syntax) readMotion(l, x, y, w, h int, ref int8, v motion) {
	if !m.s.cabac {
		v.x += int16(m.r.SE())
		v.y += int16(m.r.SE())
		m.fill(l, x, y, w, h, ref, v)
		return
	}
	at := cacheStart + y*cacheWide + x
	a, b := m.turns[l][at-1], m.turns[l][at-cacheWide]
	dx := m.readTurn(40, int(a[0])+int(b[0]))
	dy := m.readTurn(47, int(a[1])+int(b[1]))
	v.x += int16(dx)
	v.y += int16(dy)
	m.fill(l, x, y, w, h, ref, v)
	m.fillTurns(l, x, y, w, h, [2]uint8{uint8(min(max(dx, -dx), 127)), uint8(min(max(dy, -dy), 127))})
}

func (m *syntax) readTurn(base, near int) int32 {
	a := &m.a
	if a.Bin(base+one(near > 2)+one(near > 32)) == 0 {
		return 0
	}
	v := int32(1)
	for context := base + 3; v < 9 && a.Bin(context) != 0; v++ {
		if context < base+6 {
			context++
		}
	}
	if v == 9 {
		k := 3
		for ; k < 24 && a.Bypass() != 0; k++ {
			v += 1 << k
		}
		for k--; k >= 0; k-- {
			v += int32(a.Bypass()) << k
		}
	}
	if a.Bypass() != 0 {
		return -v
	}
	return v
}

// guess derives the motion of the 8x8 blocks in which (B_Skip and direct, 8.4.1.2).
func (m *macroblocks) guess(which uint8) {
	s := m.s
	for l := range 2 {
		for b := range 4 {
			if which>>b&1 != 0 {
				m.fillTurns(l, b&1*2, b>>1*2, 2, 2, [2]uint8{})
			}
		}
	}
	col := s.lists[1][0]
	col.Await(m.y*16 + 12) // its motion is there before its samples are
	mvs, refs, whos := [2][]motion{col.mv[0][m.at*16:][:16], col.mv[1][m.at*16:][:16]},
		[2][]int8{col.ref[0][m.at*4:][:4], col.ref[1][m.at*4:][:4]}, [2][]int32{col.who[0][m.at*4:][:4], col.who[1][m.at*4:][:4]}
	corners := [4]int{0, 3, 12, 15}
	if !s.spatial {
		for b := range 4 {
			if which>>b&1 == 0 {
				continue
			}
			from := one(refs[0][b] < 0)
			ref, whole := int8(0), refs[from][b] < 0
			if !whole {
				who := whos[from][b]
				for k := range s.counts[0] {
					if s.lists[0][k].id == who {
						ref = int8(k)
						break
					}
				}
			}
			for k := range 4 {
				x, y := b&1*2+k&1, b>>1*2+k>>1
				at := y*4 + x
				if s.direct8x8 {
					at = corners[b]
				}
				var v, w motion
				if !whole {
					v = mvs[from][at]
					if s.long[0][ref] {
						w = motion{}
					} else {
						full, f := v, s.distance[ref]
						v = motion{int16((f*int32(full.x) + 128) >> 8), int16((f*int32(full.y) + 128) >> 8)}
						w = motion{v.x - full.x, v.y - full.y}
					}
				}
				m.fill(0, x, y, 1, 1, ref, v)
				m.fill(1, x, y, 1, 1, 0, w)
			}
		}
		return
	}
	var ref [2]int8
	var v [2]motion
	for l := range 2 {
		c := m.refs[l][cacheStart-cacheWide+4]
		if c == unknown {
			c = m.refs[l][0]
		}
		// The least of those that are references.
		ref[l] = int8(min(uint8(m.refs[l][cacheStart-1]), uint8(m.refs[l][cacheStart-cacheWide]), uint8(c)))
		if ref[l] >= 0 {
			v[l] = m.predict(l, 0, 0, 4, ref[l])
		} else {
			ref[l] = unused
		}
	}
	if ref[0] < 0 && ref[1] < 0 {
		ref = [2]int8{0, 0}
	}
	for b := range 4 {
		if which>>b&1 == 0 {
			continue
		}
		from := one(refs[0][b] < 0)
		still := !s.long[1][0] && refs[from][b] == 0
		for k := range 4 {
			x, y := b&1*2+k&1, b>>1*2+k>>1
			at := y*4 + x
			if s.direct8x8 {
				at = corners[b]
			}
			zero := false
			if still {
				w := mvs[from][at]
				zero = w.x >= -1 && w.x <= 1 && w.y >= -1 && w.y <= 1
			}
			for l := range 2 {
				u := v[l]
				if zero && ref[l] == 0 {
					u = motion{}
				}
				m.fill(l, x, y, 1, 1, ref[l], u)
			}
		}
	}
}

// compensate predicts the macroblock from other pictures with move, in the largest blocks that
// move as one.
func (m *syntax) compensate(move func(x, y, w, h int)) {
	same := func(x, y, w, h int) bool {
		at := cacheStart + y*cacheWide + x
		for l := range m.s.kind + 1 {
			ref, v := m.refs[l][at], m.mvs[l][at]
			for j := range h {
				for i := range w {
					if k := at + j*cacheWide + i; m.refs[l][k] != ref || ref >= 0 && m.mvs[l][k] != v {
						return false
					}
				}
			}
		}
		return true
	}
	if same(0, 0, 4, 4) {
		m.cur.whole = true
		move(0, 0, 4, 4)
		return
	}
	if same(0, 0, 4, 2) && same(0, 2, 4, 2) {
		move(0, 0, 4, 2)
		move(0, 2, 4, 2)
		return
	}
	if same(0, 0, 2, 4) && same(2, 0, 2, 4) {
		move(0, 0, 2, 4)
		move(2, 0, 2, 4)
		return
	}
	for b := range 4 {
		x, y := b&1*2, b>>1*2
		switch {
		case same(x, y, 2, 2):
			move(x, y, 2, 2)
		case same(x, y, 2, 1) && same(x, y+1, 2, 1):
			move(x, y, 2, 1)
			move(x, y+1, 2, 1)
		case same(x, y, 1, 2) && same(x+1, y, 1, 2):
			move(x, y, 1, 2)
			move(x+1, y, 1, 2)
		default:
			for k := range 4 {
				move(x+k&1, y+k>>1, 1, 1)
			}
		}
	}
}

// move predicts a block of w x h 4x4 blocks from one or two pictures, and weighs them.
func (m *macroblocks) move(x, y, w, h int) {
	s, p := m.s, m.p
	at := cacheStart + y*cacheWide + x
	ref := [2]int8{m.refs[0][at], unused}
	if s.kind == sliceB {
		ref[1] = m.refs[1][at]
	}
	left, top := (m.x*4+x)*4, (m.y*4+y)*4
	w, h = w*4, h*4
	luma := p.y[top*p.strideY+left:]
	atC := top/2*p.strideC + left/2
	chroma := [2][]byte{p.u[atC:], p.v[atC:]}
	if ref[0] >= 0 && ref[1] >= 0 {
		// The second goes aside, to be mixed in.
		one, two := s.lists[0][ref[0]&31], s.lists[1][ref[1]&31]
		m.fetch(luma, p.strideY, chroma, p.strideC, one, left, top, w, h, m.mvs[0][at])
		aside := [2][]byte{m.aside[256:], m.aside[256+8:]}
		m.fetch(m.aside[:], 16, aside, 16, two, left, top, w, h, m.mvs[1][at])
		even := weight{1, 0}
		a, b, shifts := [3]weight{even, even, even}, [3]weight{even, even, even}, [2]int{0, 0}
		if s.weighing {
			a, b, shifts = s.weights[0][ref[0]&31], s.weights[1][ref[1]&31], s.shift
		} else if s.implicit != nil {
			k := int32(s.implicit[ref[0]&31][ref[1]&31])
			if k != 32 {
				a, b, shifts = [3]weight{{64 - k, 0}, {64 - k, 0}, {64 - k, 0}}, [3]weight{{k, 0}, {k, 0}, {k, 0}}, [2]int{5, 5}
			}
		}
		m.tools.mix(luma, p.strideY, m.aside[:], 16, w, h, a[0], b[0], shifts[0])
		m.tools.mix(chroma[0], p.strideC, aside[0], 16, w/2, h/2, a[1], b[1], shifts[1])
		m.tools.mix(chroma[1], p.strideC, aside[1], 16, w/2, h/2, a[2], b[2], shifts[1])
		return
	}
	l := one(ref[0] < 0)
	if ref[l] < 0 {
		return
	}
	m.fetch(luma, p.strideY, chroma, p.strideC, s.lists[l][ref[l]&31], left, top, w, h, m.mvs[l][at])
	if s.weighing {
		k := &s.weights[l][ref[l]&31]
		weigh(luma, p.strideY, w, h, k[0], s.shift[0], 255)
		weigh(chroma[0], p.strideC, w/2, h/2, k[1], s.shift[1], 255)
		weigh(chroma[1], p.strideC, w/2, h/2, k[2], s.shift[1], 255)
	}
}

func clampTo[S sample](v, most int32) S {
	if uint32(v) > uint32(most) {
		return S(^(v >> 31) & most)
	}
	return S(v)
}

// weigh scales a prediction (8.4.2.3).
func weigh[S sample](to []S, stride, w, h int, by weight, shift int, most int32) {
	if by.offset == 0 && by.scale == 1<<shift {
		return
	}
	half := int32(1) << shift >> 1
	for y := range h {
		row := to[y*stride:][:w]
		for x, v := range row {
			row[x] = clampTo[S]((int32(v)*by.scale+half)>>shift+by.offset, most)
		}
	}
}

// mix averages two predictions, or weighs them.
func (t *tools[S]) mix(to []S, stride int, from []S, strideFrom, w, h int, a, b weight, shift int) {
	if a.scale == b.scale && a.scale == 1<<shift && a.offset+b.offset == 0 {
		t.average(to, stride, from, strideFrom, w, h)
		return
	}
	round, offset := int32(1)<<shift, (a.offset+b.offset+1)>>1
	for y := range h {
		row, other := to[y*stride:][:w], from[y*strideFrom:][:w]
		for x, v := range row {
			row[x] = clampTo[S]((int32(v)*a.scale+int32(other[x])*b.scale+round)>>(shift+1)+offset, t.most)
		}
	}
}

func averageGo[S sample](to []S, stride int, from []S, strideFrom, w, h int) {
	for y := range h {
		row, other := to[y*stride:][:w], from[y*strideFrom:][:w]
		for x, v := range row {
			row[x] = S((int(v) + int(other[x]) + 1) >> 1)
		}
	}
}

// fetch copies a block of a picture, moved by v, in quarters of a sample (8.4.2.2).
func (m *macroblocks) fetch(luma []byte, stride int, chroma [2][]byte, strideC int, from *picture, x, y, w, h int, v motion) {
	fx, fy := int(v.x)&3, int(v.y)&3
	x0, y0 := x+int(v.x)>>2, y+int(v.y)>>2
	wide, high := m.wide*16, m.high*16
	from.Await(min(max(y0+h+3, 1), high))
	source, strideFrom, at := from.y, from.strideY, 0
	// Interpolation looks two samples back and three ahead.
	if x0 < 2 || y0 < 2 || x0+w+3 > wide || y0+h+3 > high {
		surround(m.edge[:], from.y, from.strideY, wide, high, x0-2, y0-2, w+5, h+5)
		source, strideFrom, at = m.edge[:], edgeStride, 2*edgeStride+2
	} else {
		at = y0*strideFrom + x0
	}
	m.tools.interpolate(luma, stride, source, strideFrom, at, w, h, fx, fy, m.second[:])

	fx, fy = int(v.x)&7, int(v.y)&7
	x0, y0 = x/2+int(v.x)>>3, y/2+int(v.y)>>3
	w, h, wide, high = w/2, h/2, wide/2, high/2
	for k, plane := range [2][]byte{from.u, from.v} {
		source, strideFrom, at := plane, from.strideC, 0
		if x0 < 0 || y0 < 0 || x0+w+1 > wide || y0+h+1 > high {
			surround(m.edge[:], plane, from.strideC, wide, high, x0, y0, w+1, h+1)
			source, strideFrom, at = m.edge[:], edgeStride, 0
		} else {
			at = y0*strideFrom + x0
		}
		blend(chroma[k], strideC, source[at:], strideFrom, w, h, fx, fy)
	}
}

const edgeStride = 32

// surround copies a block that reaches outside the picture, whose border goes on forever.
func surround[S sample](edge, from []S, stride, wide, high, x, y, w, h int) {
	for j := range h {
		row := from[min(max(y+j, 0), high-1)*stride:][:wide]
		to := edge[j*edgeStride:][:w]
		for i := range to {
			to[i] = row[min(max(x+i, 0), wide-1)]
		}
	}
}

// tools are the inner loops, for samples of up to most.
type tools[S sample] struct {
	most int32
	// across, down and both filter for halves; average mixes in a second prediction.
	across, down, both, average func(to []S, stride int, from []S, strideFrom, w, h int)
	blend                       func(to []S, stride int, from []S, strideFrom, w, h, fx, fy int)
}

func toolsOf[S sample](depth int) *tools[S] {
	if depth == 8 {
		var halves [24 * 32]int16
		quick := &tools[byte]{255, across, down, func(to []byte, stride int, from []byte, strideFrom, w, h int) {
			both(to, stride, from, strideFrom, w, h, &halves)
		}, average, blend}
		if t, ok := any(quick).(*tools[S]); ok {
			return t
		}
	}
	var halves [24 * 32]int32
	most := int32(1)<<depth - 1
	return &tools[S]{most, func(to []S, stride int, from []S, strideFrom, w, h int) {
		acrossGo(to, stride, from, strideFrom, w, h, most)
	}, func(to []S, stride int, from []S, strideFrom, w, h int) {
		downGo(to, stride, from, strideFrom, w, h, most)
	}, func(to []S, stride int, from []S, strideFrom, w, h int) {
		bothGo(to, stride, from, strideFrom, w, h, &halves, most)
	}, averageGo[S], blendGo[S]}
}

// interpolate is the luma prediction. Halves come from a filter over six samples, and
// quarters are the average of the two nearest of those. second is room for 16 rows of 16.
func (t *tools[S]) interpolate(to []S, stride int, from []S, strideFrom, at, w, h, fx, fy int, second []S) {
	if fx|fy == 0 {
		for y := range h {
			copy(to[y*stride:][:w], from[at+y*strideFrom:][:w])
		}
		return
	}
	switch {
	case fy == 0:
		t.across(to, stride, from[at-2:], strideFrom, w, h)
		if fx != 2 {
			t.average(to, stride, from[at+fx>>1:], strideFrom, w, h)
		}
	case fx == 0:
		t.down(to, stride, from[at-2*strideFrom:], strideFrom, w, h)
		if fy != 2 {
			t.average(to, stride, from[at+fy>>1*strideFrom:], strideFrom, w, h)
		}
	case fx&1 != 0 && fy&1 != 0:
		t.across(to, stride, from[at-2+fy>>1*strideFrom:], strideFrom, w, h)
		t.down(second, 16, from[at+fx>>1-2*strideFrom:], strideFrom, w, h)
		t.average(to, stride, second, 16, w, h)
	default:
		t.both(to, stride, from[at-2-2*strideFrom:], strideFrom, w, h)
		if fx == 2 && fy != 2 {
			t.across(second, 16, from[at-2+fy>>1*strideFrom:], strideFrom, w, h)
			t.average(to, stride, second, 16, w, h)
		} else if fy == 2 && fx != 2 {
			t.down(second, 16, from[at+fx>>1-2*strideFrom:], strideFrom, w, h)
			t.average(to, stride, second, 16, w, h)
		}
	}
}

// across, down and both filter for the halves between samples of a row, of a column, and
// of four. from starts two samples before the block, each way that is filtered.
func acrossGo[S sample](to []S, stride int, from []S, strideFrom, w, h int, most int32) {
	for y := range h {
		row, f := to[y*stride:][:w], from[y*strideFrom:][:w+5]
		for x := range row {
			s := f[x : x+6 : x+6]
			row[x] = clampTo[S]((int32(s[0])+int32(s[5])-5*(int32(s[1])+int32(s[4]))+20*(int32(s[2])+int32(s[3]))+16)>>5, most)
		}
	}
}

func downGo[S sample](to []S, stride int, from []S, strideFrom, w, h int, most int32) {
	for y := range h {
		row := to[y*stride:][:w]
		a, b, c := from[y*strideFrom:][:w], from[(y+1)*strideFrom:][:w], from[(y+2)*strideFrom:][:w]
		d, e, f := from[(y+3)*strideFrom:][:w], from[(y+4)*strideFrom:][:w], from[(y+5)*strideFrom:][:w]
		for x := range row {
			row[x] = clampTo[S]((int32(a[x])+int32(f[x])-5*(int32(b[x])+int32(e[x]))+20*(int32(c[x])+int32(d[x]))+16)>>5, most)
		}
	}
}

func bothGo[S sample, H int16 | int32](to []S, stride int, from []S, strideFrom, w, h int, halves *[24 * 32]H, most int32) {
	for y := range h + 5 {
		row, f := halves[y*32:][:w], from[y*strideFrom:][:w+5]
		for x := range row {
			s := f[x : x+6 : x+6]
			row[x] = H(int32(s[0]) + int32(s[5]) - 5*(int32(s[1])+int32(s[4])) + 20*(int32(s[2])+int32(s[3])))
		}
	}
	for y := range h {
		row := to[y*stride:][:w]
		f := halves[y*32:]
		for x := range row {
			row[x] = clampTo[S]((int32(f[x])+int32(f[x+160])-5*(int32(f[x+32])+int32(f[x+128]))+20*(int32(f[x+64])+int32(f[x+96]))+512)>>10, most)
		}
	}
}

// blendGo is the chroma prediction, in eighths of a sample.
func blendGo[S sample](to []S, stride int, from []S, strideFrom, w, h, fx, fy int) {
	a, b, c, d := (8-fx)*(8-fy), fx*(8-fy), (8-fx)*fy, fx*fy
	for y := range h {
		row, f, g := to[y*stride:][:w], from[y*strideFrom:][:w+1], from[y*strideFrom:]
		if fy != 0 {
			g = from[(y+1)*strideFrom:]
		}
		g = g[:w+1]
		for x := range row {
			row[x] = S((a*int(f[x]) + b*int(f[x+1]) + c*int(g[x]) + d*int(g[x+1]) + 32) >> 6)
		}
	}
}
