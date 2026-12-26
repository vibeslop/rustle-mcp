package vp8

// smooth evens out the edges between blocks (15). Prediction within a frame uses samples as
// they were before, so it runs once the frame is whole.
func (d *decoder) smooth() {
	for y := range d.down {
		for x := range d.across {
			m := &d.blocks[(y+1)*d.stride+x+1]
			level := d.levelOf(m)
			if level == 0 {
				continue
			}
			inside := level
			if d.sharp > 0 {
				inside >>= 1
				if d.sharp > 4 {
					inside >>= 1
				}
				inside = min(inside, 9-d.sharp)
			}
			inside = max(inside, 1)
			busy := 0
			switch {
			case level >= 40 && !d.key:
				busy = 3
			case level >= 40 || level >= 20 && !d.key:
				busy = 2
			case level >= 15:
				busy = 1
			}
			outer := limits{int32((level+2)*2 + inside), int32(inside), int32(busy)}
			inner := outer
			inner.edge -= 4
			if d.simple {
				d.simply(x, y, m.inner, outer.edge, inner.edge)
				continue
			}
			for i, plane := range d.now.planes {
				stride, size := d.now.strides[i], 16
				if i > 0 {
					size = 8
				}
				at := size * (y*stride + x)
				if x > 0 {
					outer.smooth(plane[at-4:], 1, stride, size, true)
				}
				if m.inner {
					for k := 4; k < size; k += 4 {
						inner.smooth(plane[at+k-4:], 1, stride, size, false)
					}
				}
				if y > 0 {
					outer.smooth(plane[at-4*stride:], stride, 1, size, true)
				}
				if m.inner {
					for k := 4; k < size; k += 4 {
						inner.smooth(plane[at+(k-4)*stride:], stride, 1, size, false)
					}
				}
			}
		}
	}
}

// levelOf is how strongly a macroblock's edges are smoothed (9.6).
func (d *decoder) levelOf(m *macroblock) int {
	level := d.level
	if d.segmented {
		if d.absolute {
			level = d.segmentLevel[m.segment]
		} else {
			level += d.segmentLevel[m.segment]
		}
		level = min(max(level, 0), 63)
	}
	if !d.adjusted {
		return level
	}
	level += d.refAdjust[m.ref]
	switch m.mode {
	case byParts:
		level += d.modeAdjust[0]
	case zero:
		level += d.modeAdjust[1]
	case nearest, near, explicit:
		level += d.modeAdjust[2]
	case split:
		level += d.modeAdjust[3]
	}
	return min(max(level, 0), 63)
}

// limits are how much samples may differ for an edge to be smoothed: across the edge and
// between neighbours on either side, and above what it counts as busy.
type limits struct{ edge, inside, busy int32 }

func abs(v int32) int32 {
	s := v >> 31
	return (v ^ s) - s
}

// within keeps a value to -128 to 127.
func within(v int32) int32 { return min(max(v, -128), 127) }

// smooth evens out an edge size samples long, between the fourth and the fifth sample of
// lines whose samples are step apart. Those lines are along apart.
func (l limits) smooth(s []uint8, step, along, size int, outer bool) {
	for i := range size {
		s := s[i*along:]
		_ = s[7*step]
		p3, p2, p1, p0 := int32(s[0]), int32(s[step]), int32(s[2*step]), int32(s[3*step])
		q0, q1, q2, q3 := int32(s[4*step]), int32(s[5*step]), int32(s[6*step]), int32(s[7*step])
		if abs(p0-q0)*2+abs(p1-q1)>>1 > l.edge || abs(p3-p2) > l.inside || abs(p2-p1) > l.inside || abs(p1-p0) > l.inside ||
			abs(q3-q2) > l.inside || abs(q2-q1) > l.inside || abs(q1-q0) > l.inside {
			continue
		}
		if abs(p1-p0) > l.busy || abs(q1-q0) > l.busy {
			a := within(within(p1-q1) + 3*(q0-p0))
			s[4*step] = clip(q0 - min(a+4, 127)>>3)
			s[3*step] = clip(p0 + min(a+3, 127)>>3)
			continue
		}
		if outer {
			w := within(within(p1-q1) + 3*(q0-p0))
			a := (27*w + 63) >> 7
			s[3*step], s[4*step] = clip(p0+a), clip(q0-a)
			a = (18*w + 63) >> 7
			s[2*step], s[5*step] = clip(p1+a), clip(q1-a)
			a = (9*w + 63) >> 7
			s[step], s[6*step] = clip(p2+a), clip(q2-a)
			continue
		}
		a := within(3 * (q0 - p0))
		b := min(a+4, 127) >> 3
		s[4*step] = clip(q0 - b)
		s[3*step] = clip(p0 + min(a+3, 127)>>3)
		b = (b + 1) >> 1
		s[5*step], s[2*step] = clip(q1-b), clip(p1+b)
	}
}

// simply is the simpler way, of luma alone.
func (d *decoder) simply(x, y int, inside bool, outer, inner int32) {
	plane, stride := d.now.planes[0], d.now.strides[0]
	at := 16 * (y*stride + x)
	edge := func(s []uint8, step, along int, limit int32) {
		for i := range 16 {
			s := s[i*along:]
			p1, p0, q0, q1 := int32(s[0]), int32(s[step]), int32(s[2*step]), int32(s[3*step])
			if abs(p0-q0)*2+abs(p1-q1)>>1 > limit {
				continue
			}
			a := within(within(p1-q1) + 3*(q0-p0))
			s[2*step] = clip(q0 - min(a+4, 127)>>3)
			s[step] = clip(p0 + min(a+3, 127)>>3)
		}
	}
	if x > 0 {
		edge(plane[at-2:], 1, stride, outer)
	}
	if inside {
		for k := 4; k < 16; k += 4 {
			edge(plane[at+k-2:], 1, stride, inner)
		}
	}
	if y > 0 {
		edge(plane[at-2*stride:], stride, 1, outer)
	}
	if inside {
		for k := 4; k < 16; k += 4 {
			edge(plane[at+(k-2)*stride:], stride, 1, inner)
		}
	}
}
