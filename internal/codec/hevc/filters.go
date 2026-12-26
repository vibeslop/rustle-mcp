package hevc

// filters is what sample adaptive offset needs of samples it has already changed.
type filters struct {
	// rows is a row of CTBs as deblocked, with the sample row above and the one below, for
	// each plane.
	rows [3][]uint16
}

// settle filters the next row of CTBs (8.7), and says how much of the picture is done.
func (c *coder) settle() {
	row := c.smoothed
	c.smoothed++
	c.deblock(row, true)
	c.deblock(row, false) // and up to three rows of samples above
	if !c.sao {
		c.p.Reach(c.smoothed<<c.logCTB - 4)
		return
	}
	// Sample adaptive offset looks at the samples below as deblocked.
	if row > 0 {
		c.offset(row - 1)
		c.p.Reach(row << c.logCTB)
	}
	if c.smoothed == c.high {
		c.offset(row)
	}
}

// finish does what is left when every slice is decoded.
func (c *coder) finish() {
	for ; c.whole < c.high; c.whole++ {
		c.keep(c.whole)
	}
	for c.smoothed < c.high {
		c.settle()
	}
}

func (c *coder) offset(row int) {
	c.offsetPlane(row, 0)
	if c.chroma != 0 {
		c.offsetPlane(row, 1)
		c.offsetPlane(row, 2)
	}
}

// strength is how much the edge between two blocks needs smoothing (8.7.2.4).
func (c *coder) strength(p, q int, transform bool) int {
	if (c.info[p]|c.info[q])&isIntra != 0 {
		return 2
	}
	if transform && (c.info[p]|c.info[q])&isCoded != 0 {
		return 1
	}
	a, b := &c.motions[p], &c.motions[q]
	far := func(v, w vector) bool {
		x, y := int32(v.x)-int32(w.x), int32(v.y)-int32(w.y)
		return x >= 4 || x <= -4 || y >= 4 || y <= -4
	}
	if a.picture == b.picture {
		if a.picture[0] != a.picture[1] {
			return one(a.ref[0] >= 0 && far(a.by[0], b.by[0]) || a.ref[1] >= 0 && far(a.by[1], b.by[1]))
		}
		return one((far(a.by[0], b.by[0]) || far(a.by[1], b.by[1])) && (far(a.by[0], b.by[1]) || far(a.by[1], b.by[0])))
	}
	if a.picture[0] != b.picture[1] || a.picture[1] != b.picture[0] {
		return 1
	}
	return one(a.ref[0] >= 0 && far(a.by[0], b.by[1]) || a.ref[1] >= 0 && far(a.by[1], b.by[0]))
}

// deblock smooths the edges in a row of CTBs: those between columns, or between rows.
func (c *coder) deblock(row int, columns bool) {
	stepX, stepY := 1, 2 // in blocks: edges are 8 samples apart
	transform, either := uint8(topTransform), uint8(topTransform|topPrediction)
	back := c.across4
	if columns {
		stepX, stepY = 2, 1
		transform, either = leftTransform, leftTransform|leftPrediction
		back = 1
	}
	perCTB := 1 << (c.logCTB - 2)
	luma, stride := c.p.planes[0], c.p.strides[0]
	for by := row * perCTB; by < min((row+1)*perCTB, c.down4); by += stepY {
		line := by * c.across4
		for bx := 0; bx < c.across4; bx += stepX {
			q := line + bx
			edge := c.edges[q] & either
			if edge == 0 {
				continue
			}
			p := q - back
			strength := c.strength(p, q, edge&transform != 0)
			if strength == 0 {
				continue
			}
			s := c.heads[by/perCTB*c.wide+bx/perCTB]
			qp := (int(c.qps[p]) + int(c.qps[q]) + 1) >> 1
			keepP, keepQ := c.info[p]&isUnfiltered != 0, c.info[q]&isUnfiltered != 0
			depth := c.depth[0]
			beta := int32(betas[min(max(qp+s.beta, 0), 51)]) << (depth - 8)
			tc := int32(tcs[min(max(qp+2*(strength-1)+s.tc, 0), 53)]) << (depth - 8)
			at := by*4*stride + bx*4
			if columns {
				smoothEdge(luma, at, 1, stride, beta, tc, int32(1)<<depth-1, keepP, keepQ)
			} else {
				smoothEdge(luma, at, stride, 1, beta, tc, int32(1)<<depth-1, keepP, keepQ)
			}
			if strength < 2 || c.chroma == 0 {
				continue
			}
			// Chroma's edges are 8 of its own samples apart.
			across, along := bx*4>>c.subX, 4>>c.subY
			if !columns {
				across, along = by*4>>c.subY, 4>>c.subX
			}
			if across&7 != 0 {
				continue
			}
			for plane := 1; plane < 3; plane++ {
				depth := c.depth[plane]
				qp := chromaQP(c.chroma, qp+s.pps.chromaQP[plane])
				tc := int32(tcs[min(max(qp+2+s.tc, 0), 53)]) << (depth - 8)
				if tc == 0 {
					continue
				}
				stride := c.p.strides[plane]
				at := by*4>>c.subY*stride + bx*4>>c.subX
				between, next := 1, stride
				if !columns {
					between, next = stride, 1
				}
				smoothColor(c.p.planes[plane], at, between, next, along, tc, int32(1)<<depth-1, keepP, keepQ)
			}
		}
	}
}

func distance(a, b int32) int32 { return max(a-b, b-a) }

// smoothEdge filters four lines across a luma edge (8.7.2.5.3 to 8.7.2.5.7). Samples of a
// line are step apart, lines are next.
func smoothEdge(s []uint16, at, step, next int, beta, tc, most int32, keepP, keepQ bool) {
	s = s[at-4*step:]
	line := func(k int) (p3, p2, p1, p0, q0, q1, q2, q3 int32) {
		s := s[k*next:]
		return int32(s[0]), int32(s[step]), int32(s[2*step]), int32(s[3*step]), int32(s[4*step]), int32(s[5*step]), int32(s[6*step]), int32(s[7*step])
	}
	a3, a2, a1, a0, b0, b1, b2, b3 := line(0)
	c3, c2, c1, c0, d0, d1, d2, d3 := line(3)
	p, q := distance(a2+a0, 2*a1), distance(b2+b0, 2*b1)
	r, t := distance(c2+c0, 2*c1), distance(d2+d0, 2*d1)
	if p+q+r+t >= beta {
		return
	}
	flat := func(d, p3, p0, q0, q3 int32) bool {
		return 2*d < beta>>2 && distance(p3, p0)+distance(q0, q3) < beta>>3 && distance(p0, q0) < (5*tc+1)>>1
	}
	if flat(p+q, a3, a0, b0, b3) && flat(r+t, c3, c0, d0, d3) {
		for k := range 4 {
			p3, p2, p1, p0, q0, q1, q2, q3 := line(k)
			s := s[k*next:]
			held := func(v, was int32) uint16 { return uint16(min(max(v, was-2*tc), was+2*tc)) }
			if !keepP {
				s[3*step] = held((p2+2*p1+2*p0+2*q0+q1+4)>>3, p0)
				s[2*step] = held((p2+p1+p0+q0+2)>>2, p1)
				s[step] = held((2*p3+3*p2+p1+p0+q0+4)>>3, p2)
			}
			if !keepQ {
				s[4*step] = held((p1+2*p0+2*q0+2*q1+q2+4)>>3, q0)
				s[5*step] = held((p0+q0+q1+q2+2)>>2, q1)
				s[6*step] = held((p0+q0+q1+3*q2+2*q3+4)>>3, q2)
			}
		}
		return
	}
	side := (beta + beta>>1) >> 3
	moreP, moreQ := p+r < side, q+t < side
	for k := range 4 {
		_, p2, p1, p0, q0, q1, q2, _ := line(k)
		s := s[k*next:]
		d := (9*(q0-p0) - 3*(q1-p1) + 8) >> 4
		if max(d, -d) >= tc*10 {
			continue
		}
		d = min(max(d, -tc), tc)
		if !keepP {
			s[3*step] = uint16(min(max(p0+d, 0), most))
			if moreP {
				e := min(max(((p2+p0+1)>>1-p1+d)>>1, -(tc>>1)), tc>>1)
				s[2*step] = uint16(min(max(p1+e, 0), most))
			}
		}
		if !keepQ {
			s[4*step] = uint16(min(max(q0-d, 0), most))
			if moreQ {
				e := min(max(((q2+q0+1)>>1-q1-d)>>1, -(tc>>1)), tc>>1)
				s[5*step] = uint16(min(max(q1+e, 0), most))
			}
		}
	}
}

func smoothColor(s []uint16, at, step, next, lines int, tc, most int32, keepP, keepQ bool) {
	for range lines {
		p1, p0, q0, q1 := int32(s[at-2*step]), int32(s[at-step]), int32(s[at]), int32(s[at+step])
		d := min(max(((q0-p0)<<2+p1-q1+4)>>3, -tc), tc)
		if !keepP {
			s[at-step] = uint16(min(max(p0+d, 0), most))
		}
		if !keepQ {
			s[at] = uint16(min(max(q0-d, 0), most))
		}
		at += next
	}
}

// offsetPlane is sample adaptive offset for one plane of a row of CTBs (8.7.3).
func (c *coder) offsetPlane(ry, plane int) {
	samples, stride := c.p.planes[plane], c.p.strides[plane]
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.subX, c.subY
	}
	wide, high := c.width>>subX, c.height>>subY
	blockW, blockH := 1<<c.logCTB>>subX, 1<<c.logCTB>>subY
	// before holds rows as deblocked: the one above, this row of CTBs, the one below. A
	// sample's neighbours across CTBs must be those from before any was changed.
	f := &c.filter
	if n := wide * (blockH + 2); len(f.rows[plane]) != n {
		f.rows[plane] = make([]uint16, n)
	}
	before := f.rows[plane]
	top := ry * blockH
	h := min(blockH, high-top)
	any := false
	for rx := range c.wide {
		any = any || c.saos[ry*c.wide+rx][plane].kind != 0
	}
	copy(before[:wide], before[blockH*wide:][:wide])
	if !any {
		// The next row of CTBs needs this one's last row all the same.
		copy(before[blockH*wide:][:wide], samples[(top+h-1)*stride:][:wide])
		return
	}
	for j := range min(h+1, high-top) {
		copy(before[(1+j)*wide:][:wide], samples[(top+j)*stride:][:wide])
	}
	for rx := range c.wide {
		rs := ry*c.wide + rx
		if o := &c.saos[rs][plane]; o.kind != 0 && c.address[rs] >= 0 {
			left := rx * blockW
			w := min(blockW, wide-left)
			c.adjust(o, plane, rs, samples[top*stride+left:], stride, before, wide, left, w, h)
		}
	}
}

// adjust changes one CTB's plane. before is as offset has it.
func (c *coder) adjust(o *saoParams, plane, rs int, to []uint16, stride int, before []uint16, across, left, w, h int) {
	depth := c.depth[plane]
	most := int32(1)<<depth - 1
	if o.kind == 1 {
		var by [32]int32
		for k, v := range o.offsets {
			by[(int(o.class)+k)&31] = int32(v)
		}
		for j := range h {
			row, from := to[j*stride:][:w], before[(1+j)*across+left:][:w]
			for i, v := range from {
				row[i] = uint16(min(max(int32(v)+by[v>>(depth-5)&31], 0), most))
			}
		}
	} else {
		dx, dy := [4]int{-1, 0, -1, 1}[o.class], [4]int{0, -1, -1, -1}[o.class]
		by := [5]int32{int32(o.offsets[0]), int32(o.offsets[1]), 0, int32(o.offsets[2]), int32(o.offsets[3])}
		// open is whether the samples in the CTBs around may be looked at.
		var open [3][3]bool
		for j := range 3 {
			for i := range 3 {
				open[j][i] = c.reaches(rs, i-1, j-1)
			}
		}
		zone := func(at, n int) int {
			switch {
			case at < 0:
				return 0
			case at >= n:
				return 2
			}
			return 1
		}
		for j := range h {
			row := to[j*stride:][:w]
			at := (1+j)*across + left
			up, down := zone(j+dy, h), zone(j-dy, h)
			if up == 1 && down == 1 || open[up][1] && open[down][1] {
				first, last := 0, w
				if dx != 0 {
					first, last = 1, w-1
				}
				for i := first; i < last; i++ {
					v := int32(before[at+i])
					a, b := int32(before[at+i+dx+dy*across]), int32(before[at+i-dx-dy*across])
					row[i] = uint16(min(max(v+by[2+sign(v-a)+sign(v-b)], 0), most))
				}
			}
			if dx == 0 {
				continue
			}
			for _, i := range [2]int{0, w - 1} {
				if open[up][zone(i+dx, w)] && open[down][zone(i-dx, w)] {
					v := int32(before[at+i])
					a, b := int32(before[at+i+dx+dy*across]), int32(before[at+i-dx-dy*across])
					row[i] = uint16(min(max(v+by[2+sign(v-a)+sign(v-b)], 0), most))
				}
			}
		}
	}
	if !c.s.bypass && !(c.pcm && c.pcmUnfiltered) {
		return
	}
	// Lossless blocks stay as they were.
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.subX, c.subY
	}
	x0, y0 := left, rs/c.wide<<c.logCTB>>subY
	for j := range h {
		for i := range w {
			if c.info[(y0+j)<<subY>>2*c.across4+(x0+i)<<subX>>2]&isUnfiltered != 0 {
				to[j*stride+i] = before[(1+j)*across+left+i]
			}
		}
	}
}

// sign is -1, 0 or 1.
func sign(v int32) int32 { return v>>31 | int32(uint32(-v)>>31) }

// reaches is whether a CTB's samples may be compared with those of the one next to it.
func (c *coder) reaches(rs, dx, dy int) bool {
	x, y := rs%c.wide+dx, rs/c.wide+dy
	if x < 0 || y < 0 || x >= c.wide || y >= c.high {
		return false
	}
	near := y*c.wide + x
	if near == rs {
		return true
	}
	if c.address[near] < 0 {
		return false
	}
	s := c.heads[rs]
	if c.address[near] != c.address[rs] {
		later := s
		if s.place[near] > s.place[rs] {
			later = c.heads[near]
		}
		if !later.acrossSlices {
			return false
		}
	}
	return s.acrossTiles || s.tile[near] == s.tile[rs]
}
