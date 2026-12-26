package vp9

// limits are how far samples at an edge may differ for it to be smoothed, by the level.
type limits struct {
	level              bool
	edge, inner, sharp int32
}

// smooth is the loop filter (8.8).
func (c *coder) smooth() {
	h := c.h
	if h.level == 0 {
		return
	}
	deep := h.depth - 8
	var by [64]limits
	for level := range by {
		down := boolToInt(h.sharp > 0) + boolToInt(h.sharp > 4)
		inner := level >> down
		if h.sharp > 0 {
			inner = min(inner, 9-h.sharp)
		}
		inner = max(inner, 1)
		by[level] = limits{level > 0, int32(2*(level+2)+inner) << deep, int32(inner) << deep, int32(level>>4) << deep}
	}
	// By segment, reference, and whether the block has motion.
	var levels [8][4][2]*limits
	for segment := range levels {
		level := h.level
		if h.has(uint8(segment), useLevel) {
			level = h.data[segment][useLevel]
			if !h.absolute {
				level += h.level
			}
			level = min(max(level, 0), 63)
		}
		for ref := range 4 {
			for moving := range 2 {
				l := level
				if h.deltas {
					scale := 1 << (h.level >> 5)
					l += h.refDeltas[ref] * scale
					if ref > inside {
						l += h.modeDeltas[moving] * scale
					}
					l = min(max(l, 0), 63)
				}
				levels[segment][ref][moving] = &by[l]
			}
		}
	}
	for row := 0; row < c.rows; row += 8 {
		for column := 0; column < c.columns; column += 8 {
			for plane := range 3 {
				c.edges(plane, row, column, false, &levels)
				c.edges(plane, row, column, true, &levels)
			}
		}
	}
}

// edges smooths the edges of blocks and transforms in one plane of a 64x64 square: those
// between samples side by side, or with down between rows (8.8.2).
func (c *coder) edges(plane, row, column int, down bool, levels *[8][4][2]*limits) {
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.h.subX, c.h.subY
	}
	stride := c.p.strides[plane]
	samples := c.p.planes[plane]
	most := int32(1)<<c.h.depth - 1
	step, along := 1, stride
	if down {
		step, along = stride, 1
	}
	for r := row; r < min(row+8, c.rows); r += 1 << subY {
		for q := column; q < min(column+8, c.columns); q += 1 << subX {
			b := c.grid[r*c.columns+q]
			l := levels[b.segment][b.ref[0]][boolToInt(b.mode >= nearest && b.mode != zero)]
			if !l.level {
				continue
			}
			transform := b.transform
			size := b.size
			if plane > 0 {
				if size < square8 {
					transform = 0
				} else {
					transform = min(transform, fitting[chromaSizes[size][subX][subY]])
				}
			}
			at := (r*8>>subY)*stride + q*8>>subX
			// Which edge of the square this is, how much of it is in the frame, and whether the
			// block starts at it.
			var edge, length, side, place, end int
			if down {
				edge, place, end = (r-row)>>subY*2, r, c.rows
				length = min(8, (c.columns-q)*8>>subX)
				if subY == 1 {
					size = max(size, square16)
				}
				side = high8[size]
			} else {
				edge, place, end = (q-column)>>subX*2, q, c.columns
				length = min(8, (c.rows-r)*8>>subY)
				if subX == 1 {
					size = max(size, square16)
				}
				side = wide8[size]
			}
			inner := !b.skip || !b.inter
			if place > 0 && (place%side == 0 || inner && edge&(1<<transform-1) == 0) {
				width := min(transform, 2)
				if width == 0 && edge&7 == 0 {
					width = 1
				}
				sub := subX
				if down {
					sub = subY
				}
				if width == 2 && sub == 1 && place == end-1 {
					width = 1
				}
				smoothEdge(samples, at, step, along, length, width, l, most)
			}
			if transform != 0 || !inner {
				continue
			}
			// The middle of the 8x8, unless that is where the frame ends.
			sub, other := subX, (c.columns-q)<<3>>subX
			if down {
				sub, other = subY, (c.rows-r)<<3>>subY
			}
			if sub == 1 && other <= 4 {
				continue
			}
			if down && subX == 1 && c.columns&1 == 1 && q+1 >= c.columns {
				continue
			}
			smoothEdge(samples, at+4*step, step, along, length, 0, l, most)
		}
	}
}

func gap(a, b int32) int32 { return max(a-b, b-a) }

// smoothEdge smooths across an edge (8.8.5). step is from one sample to the next across it,
// along to the next place on it; width says how far from it samples may change.
func smoothEdge(samples []uint16, at, step, along, length int, width uint8, l *limits, most int32) {
	flat := (most + 1) >> 8 // how little is no difference
	for range length {
		p := samples[at-4*step:]
		var p3, p2, p1, p0, q0, q1, q2, q3 int32
		if step == 1 {
			s := p[:8:8]
			p3, p2, p1, p0, q0, q1, q2, q3 = int32(s[0]), int32(s[1]), int32(s[2]), int32(s[3]), int32(s[4]), int32(s[5]), int32(s[6]), int32(s[7])
		} else {
			p3, p2, p1, p0 = int32(p[0]), int32(p[step]), int32(p[2*step]), int32(p[3*step])
			q0, q1, q2, q3 = int32(p[4*step]), int32(p[5*step]), int32(p[6*step]), int32(p[7*step])
		}
		if gap(p0, q0)*2+gap(p1, q1)/2 > l.edge || max(gap(p3, p2), gap(p2, p1), gap(p1, p0), gap(q1, q0), gap(q2, q1), gap(q3, q2)) > l.inner {
			at += along
			continue
		}
		if width == 0 || max(gap(p1, p0), gap(q1, q0), gap(p2, p0), gap(q2, q0), gap(p3, p0), gap(q3, q0)) > flat {
			narrow(samples, at, step, p1, p0, q0, q1, max(gap(p1, p0), gap(q1, q0)) > l.sharp, most)
			at += along
			continue
		}
		if width == 2 {
			wide := samples[at-8*step:]
			f := func(i int) int32 { return int32(wide[i*step]) }
			p7, p6, p5, p4, q4, q5, q6, q7 := f(0), f(1), f(2), f(3), f(12), f(13), f(14), f(15)
			if max(gap(p4, p0), gap(p5, p0), gap(p6, p0), gap(p7, p0), gap(q4, q0), gap(q5, q0), gap(q6, q0), gap(q7, q0)) <= flat {
				// Fifteen samples around each, the outermost repeated; a running sum.
				all := [16]int32{p7, p6, p5, p4, p3, p2, p1, p0, q0, q1, q2, q3, q4, q5, q6, q7}
				sum := p7*7 + p6*2 + p5 + p4 + p3 + p2 + p1 + p0 + q0 + 8
				for i := 1; i < 15; i++ {
					samples[at+(i-8)*step] = uint16(sum >> 4)
					sum += all[min(i+8, 15)] - all[max(i-7, 0)] + all[min(i+1, 15)] - all[i]
				}
				at += along
				continue
			}
		}
		samples[at-3*step] = uint16((3*p3 + 2*p2 + p1 + p0 + q0 + 4) >> 3)
		samples[at-2*step] = uint16((2*p3 + p2 + 2*p1 + p0 + q0 + q1 + 4) >> 3)
		samples[at-step] = uint16((p3 + p2 + p1 + 2*p0 + q0 + q1 + q2 + 4) >> 3)
		samples[at] = uint16((p2 + p1 + p0 + 2*q0 + q1 + q2 + q3 + 4) >> 3)
		samples[at+step] = uint16((p1 + p0 + q0 + 2*q1 + q2 + 2*q3 + 4) >> 3)
		samples[at+2*step] = uint16((p0 + q0 + q1 + 2*q2 + 3*q3 + 4) >> 3)
		at += along
	}
}

// narrow changes one or two samples each side of an edge (8.8.5.2).
func narrow(samples []uint16, at, step int, p1, p0, q0, q1 int32, sharp bool, most int32) {
	half := (most + 1) >> 1
	clamp := func(v int32) int32 { return min(max(v, -half), half-1) }
	p1, p0, q0, q1 = p1-half, p0-half, q0-half, q1-half
	by := int32(0)
	if sharp {
		by = clamp(p1 - q1)
	}
	by = clamp(by + 3*(q0-p0))
	a, b := clamp(by+4)>>3, clamp(by+3)>>3
	samples[at] = uint16(clamp(q0-a) + half)
	samples[at-step] = uint16(clamp(p0+b) + half)
	if !sharp {
		a = (a + 1) >> 1
		samples[at+step] = uint16(clamp(q1-a) + half)
		samples[at-2*step] = uint16(clamp(p1+a) + half)
	}
}
