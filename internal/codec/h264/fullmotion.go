package h264

// refers is the place in a list of the picture that a reference index means, and which part of it:
// the macroblocks of fields have two indices for each frame (8.4.2.1).
func (m *full[S]) refers(l int, ref int8) (k int, part uint8) {
	if m.pairs && m.lined {
		return int(ref >> 1 & 31), topField + (uint8(m.y&1) ^ uint8(ref&1))
	}
	return int(ref & 31), m.s.parts[l][ref&31]
}

// neighbours loads the caches' borders for lists first to last.
func (m *full[S]) neighbours(first, last int) {
	p := m.p
	// Of a field and a frame, the one has twice the references and half the height.
	convert := func(from *info, ref int8, v motion) (int8, motion) {
		if from.lined == m.lined || ref < 0 {
			return ref, v
		}
		if m.lined {
			return ref * 2, motion{v.x, v.y / 2}
		}
		return ref >> 1, motion{v.x, v.y * 2}
	}
	take := func(l int, from *info, at, x, y int) (int8, motion) {
		if from.slice == 0 {
			return unknown, motion{}
		}
		return convert(from, p.ref[l][at*4+y>>1*2+x>>1], p.mv[l][at*16+y*4+x])
	}
	turn := func(l int, from *info, x, y int) [2]uint8 {
		v := from.turns[l][y*4+x]
		if from.slice != 0 && from.lined != m.lined {
			if m.lined {
				v[1] /= 2
			} else {
				v[1] *= 2
			}
		}
		return v
	}
	for l := first; l <= last; l++ {
		refs, mvs, turns := &m.refs[l], &m.mvs[l], &m.turns[l]
		refs[0], mvs[0] = take(l, m.corner, m.cornerAt, 3, m.cornerRow)
		refs[5], mvs[5] = take(l, m.right, m.rightAt, 0, 3)
		for k := range 4 {
			refs[1+k], mvs[1+k] = take(l, m.above, m.aboveAt, k, 3)
			at := cacheStart - 1 + k*cacheWide
			refs[at], mvs[at] = take(l, m.lefts[k], m.leftAt[k], 3, m.leftRow[k])
			if m.s.cabac {
				turns[1+k], turns[at] = turn(l, m.above, k, 3), turn(l, m.lefts[k], 3, m.leftRow[k])
			}
		}
		if !m.slanted {
			continue
		}
		// What is left of a block and a line above it isn't what is left of the block above.
		lower := m.y & 1
		pair := m.at - lower*m.wide - 1
		for y := 1; y < 4; y++ {
			line, at := 4*y-1, pair
			if m.lined {
				line = 2*line + lower
				at += line >> 4 * m.wide
				line &= 15
			} else {
				line += 16 * lower
				at += line & 1 * m.wide
				line >>= 1
			}
			m.upperRef[l][y], m.upperMV[l][y] = take(l, &m.infos[at], at, 3, line>>2)
		}
	}
}

// keep stores the caches' motion with the picture, for the given number of lists.
func (m *full[S]) keep(lists int) {
	for l := range 2 {
		refs, whos, to := m.p.ref[l][m.at*4:][:4], m.p.who[l][m.at*4:][:4], m.p.mv[l][m.at*16:][:16]
		if l >= lists {
			fillWith(refs, unused)
			fillWith(whos, -1)
			clear(to)
			continue
		}
		for k := range 4 {
			ref := m.refs[l][cacheStart+(k>>1)*2*cacheWide+(k&1)*2]
			refs[k], whos[k] = ref, -1
			if ref >= 0 {
				at, part := m.refers(l, ref)
				if p := m.s.lists[l][at]; p != nil {
					whos[k] = p.id<<2 | int32(part)
				}
			}
		}
		for y := range 4 {
			copy(to[y*4:y*4+4], m.mvs[l][cacheStart+y*cacheWide:][:4])
		}
	}
}

// place is where the macroblock is in display order.
func (m *full[S]) place() int32 {
	if m.lined {
		return m.s.now[m.y&1]
	}
	return place(m.s.now, wholeFrame)
}

// placeOf is where a reference is, and whether it is a long-term one.
func (m *full[S]) placeOf(l int, ref int8) (int32, bool) {
	k, part := m.refers(l, ref)
	return place(m.s.pocs[l][k], part), m.s.long[l][k]
}

// guess derives the motion of the 8x8 blocks in which (B_Skip and direct, 8.4.1.2).
func (m *full[S]) guess(which uint8) {
	s := m.s
	for l := range 2 {
		for b := range 4 {
			if which>>b&1 != 0 {
				m.fillTurns(l, b&1*2, b>>1*2, 2, 2, [2]uint8{})
			}
		}
	}
	// col has the block in the same place, whose motion this takes after (8.4.1.2.1).
	col := s.lists[1][0]
	if col != m.p {
		col.Await(min((m.y|1)*16+12, m.high*16)) // its motion is there before its samples are
	}
	lower := m.y & 1
	top := m.at - lower*m.wide
	const (
		straight = iota
		toField  // from a frame's macroblock
		toFrame  // from a field's
	)
	from, way := m.at, straight
	lined := col.lined != nil && col.lined[top]
	switch {
	case m.lined && lined:
		if col.apart && s.lined() {
			lower = int(s.parts[1][0] - topField)
		}
		from = top + lower*m.wide
	case m.lined:
		from, way = top, toField
	case lined:
		// The field nearer in time.
		now, pocs := m.place(), s.pocs[1][0]
		nearer := one(max(pocs[0]-now, now-pocs[0]) >= max(pocs[1]-now, now-pocs[1]))
		from, way = top+nearer*m.wide, toFrame
	}
	// at finds a block of 4x4 there.
	at := func(x, y int) (l, block, eight int) {
		if s.direct8x8 {
			x, y = x>>1*3, y>>1*3
		}
		where := from
		switch way {
		case toField:
			where += y >> 1 * m.wide
			y = y >> 1 * 2
		case toFrame:
			y = m.y&1*2 + y>>1
		}
		eight = where*4 + y>>1*2 + x>>1
		return one(col.ref[0][eight] < 0), where*16 + y*4 + x, eight
	}
	if !s.spatial {
		m.guessByTime(which, way != straight, way == toField, way == toFrame, at)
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
		for k := range 4 {
			x, y := b&1*2+k&1, b>>1*2+k>>1
			zero := false
			if l, block, eight := at(x, y); !s.long[1][0] && col.ref[l][eight] == 0 {
				w := col.mv[l][block]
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

// guessByTime is temporal direct prediction (8.4.1.2.3): the block moves on as the one in the same
// place of a later picture did.
func (m *full[S]) guessByTime(which uint8, other, toField, toFrame bool, at func(x, y int) (l, block, eight int)) {
	s, col := m.s, m.s.lists[1][0]
	for b := range 4 {
		if which>>b&1 == 0 {
			continue
		}
		for k := range 4 {
			x, y := b&1*2+k&1, b>>1*2+k>>1
			l, block, eight := at(x, y)
			ref, v, w := int8(0), motion{}, motion{}
			if col.ref[l][eight] >= 0 {
				// The same picture's index in this slice, or that of its field or frame.
				id, part := col.who[l][eight]>>2, uint8(col.who[l][eight]&3)
				if s.lined() && toField {
					part = s.part
				}
				for k := range s.counts[0] {
					if s.lists[0][k].id == id && (!s.lined() || s.parts[0][k] == part) {
						ref = int8(k)
						break
					}
				}
				if m.pairs && m.lined {
					ref *= 2
					if !other && int(part-topField) != m.y&1 {
						ref++
					}
				}
				v = col.mv[l][block]
				if toField {
					v.y /= 2
				} else if toFrame {
					v.y *= 2
				}
				zero, long := m.placeOf(0, ref)
				one, _ := m.placeOf(1, 0)
				if f, ok := scale(m.place(), zero, one, long); ok {
					full := v
					v = motion{int16((f*int32(full.x) + 128) >> 8), int16((f*int32(full.y) + 128) >> 8)}
					w = motion{v.x - full.x, v.y - full.y}
				}
			}
			m.fill(0, x, y, 1, 1, ref, v)
			m.fill(1, x, y, 1, 1, 0, w)
		}
	}
}

// move predicts a block of w x h 4x4 blocks from one or two pictures, and weighs them.
func (m *full[S]) move(x, y, w, h int) {
	s := m.s
	at := cacheStart + y*cacheWide + x
	ref := [2]int8{m.refs[0][at], unused}
	if s.kind == sliceB {
		ref[1] = m.refs[1][at]
	}
	var to, aside [3][]S
	var wide, high [3]int
	for k := range to {
		if k > 0 && m.chroma == 0 {
			break
		}
		wide[k], high[k] = w*4, h*4
		left, top := x*4, y*4
		if k > 0 {
			wide[k], high[k] = w*m.chromaWide/4, h*m.chromaHigh/4
			left, top = x*m.chromaWide/4, y*m.chromaHigh/4
		}
		to[k], aside[k] = m.planes[k][m.origins[k]+top*m.steps[k]+left:], m.aside[k][:]
	}
	planes := 1 + 2*one(m.chroma != 0)
	// scaled is an explicit weight for deeper samples.
	scaled := func(l, k, plane int) weight {
		v := s.weights[l][k][plane]
		v.offset <<= m.depths[one(plane > 0)] - 8
		return v
	}
	if ref[0] >= 0 && ref[1] >= 0 {
		// The second goes aside, to be mixed in.
		m.fetch(to, m.steps, 0, ref[0], x, y, w, h, m.mvs[0][at])
		m.fetch(aside, [3]int{16, 16, 16}, 1, ref[1], x, y, w, h, m.mvs[1][at])
		implicit := int32(32)
		if s.weightedB == 2 {
			zero, long := m.placeOf(0, ref[0])
			one, longToo := m.placeOf(1, ref[1])
			implicit = implicitly(m.place(), zero, one, long || longToo)
		}
		for k := range planes {
			a, b, shift := weight{1, 0}, weight{1, 0}, 0
			if s.weighing {
				one, _ := m.refers(0, ref[0])
				two, _ := m.refers(1, ref[1])
				a, b, shift = scaled(0, one, k), scaled(1, two, k), s.shift[min(k, 1)]
			} else if implicit != 32 {
				a, b, shift = weight{64 - implicit, 0}, weight{implicit, 0}, 5
			}
			m.tools[min(k, 1)].mix(to[k], m.steps[k], aside[k], 16, wide[k], high[k], a, b, shift)
		}
		return
	}
	l := one(ref[0] < 0)
	if ref[l] < 0 {
		return
	}
	m.fetch(to, m.steps, l, ref[l], x, y, w, h, m.mvs[l][at])
	if s.weighing {
		from, _ := m.refers(l, ref[l])
		for k := range planes {
			weigh(to[k], m.steps[k], wide[k], high[k], scaled(l, from, k), s.shift[min(k, 1)], m.tools[min(k, 1)].most)
		}
	}
}

// fetch copies a block of a reference, moved by v, in quarters of a sample (8.4.2.2).
func (m *full[S]) fetch(to [3][]S, steps [3]int, l int, ref int8, x, y, w, h int, v motion) {
	at, part := m.refers(l, ref)
	from, planes := m.s.lists[l][at], &m.from[l][at]
	row, high, rows, first := m.y, m.high, 1, 0
	if part != wholeFrame {
		row, high, rows, first = m.y>>1, m.high/2, 2, int(part-topField)
	}
	left, top, w, h := (m.x*4+x)*4, (row*4+y)*4, w*4, h*4
	if from != m.p { // a field may refer to the other one of its frame, which is done
		from.Await(min(max(top+int(v.y)>>2+h+3, 1), high*16) * rows)
	}
	// block copies a block that begins at (x0, y0), and needs margin samples around it.
	block := func(plane, x0, y0, w, h, before, after int) (source []S, stride, at int) {
		stride = m.strides[plane] * rows
		source = planes[plane][first*m.strides[plane]:]
		wide, high := m.wide*16, high*16
		if plane > 0 {
			wide, high = m.wide*m.chromaWide, high/16*m.chromaHigh
		}
		if x0 < before || y0 < before || x0+w+after > wide || y0+h+after > high {
			surround(m.edge[:], source, stride, wide, high, x0-before, y0-before, w+before+after, h+before+after)
			return m.edge[:], edgeStride, before*edgeStride + before
		}
		return source, stride, y0*stride + x0
	}
	for plane := range m.lumas() {
		// Interpolation looks two samples back and three ahead.
		source, stride, at := block(plane, left+int(v.x)>>2, top+int(v.y)>>2, w, h, 2, 3)
		m.tools[min(plane, 1)].interpolate(to[plane], steps[plane], source, stride, at, w, h, int(v.x)&3, int(v.y)&3, m.second[:])
	}
	if m.chroma%3 == 0 {
		return
	}
	left, w = left/2, w/2
	fx, fy, down := int(v.x)&7, 0, int(v.y)
	if m.chroma == 1 {
		// The rows of chroma in a field aren't where those of the other are (table 8-9).
		if part != wholeFrame {
			down += 2 * (m.y&1 - first)
		}
		top, h = top/2, h/2
		fy, down = down&7, down>>3
	} else {
		fy, down = down&3*2, down>>2
	}
	for plane := 1; plane < 3; plane++ {
		source, stride, at := block(plane, left+int(v.x)>>3, top+down, w, h, 0, 1)
		m.tools[1].blend(to[plane], steps[plane], source[at:], stride, w, h, fx, fy)
	}
}
