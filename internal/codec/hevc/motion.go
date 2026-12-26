package hevc

// predictionUnit reads how a rectangle of a coding unit is predicted (7.3.8.6), and predicts
// it. It reports whether it is merged.
func (c *coder) predictionUnit(x, y, w, h, part int) bool {
	if c.Bin(atMergeFlag) != 0 {
		c.mergeUnit(x, y, w, h, part)
		return true
	}
	lists := 1
	if c.s.kind == sliceB {
		at := y>>2*c.across4 + x>>2
		if w+h != 12 && c.Bin(atInterDir+int(c.depths[at])) != 0 {
			lists = 3
		} else {
			lists = 1 + int(c.Bin(atInterDir+4))
		}
	}
	m := still
	var second [2]bool
	var difference [2]vector
	for l := range 2 {
		if lists>>l&1 == 0 {
			continue
		}
		ref, last := 0, c.s.active[l]-1
		for ref < last && ref < 2 && c.Bin(atRefIndex+ref) != 0 {
			ref++
		}
		for ref >= 2 && ref < last && c.Bypass() != 0 {
			ref++
		}
		m.ref[l] = int8(ref)
		if l == 0 || lists != 3 || !c.s.noSecondMVD {
			difference[l] = c.difference()
		}
		second[l] = c.Bin(atPredictor) != 0
	}
	for l := range 2 {
		if m.ref[l] >= 0 {
			near := c.predictor(x, y, w, h, part, l, int(m.ref[l]), second[l])
			m.by[l] = vector{near.x + difference[l].x, near.y + difference[l].y}
			m.picture[l] = c.s.slot[l][m.ref[l]]
		}
	}
	c.place(x, y, w, h, &m)
	return false
}

// place keeps a rectangle's motion and predicts it.
func (c *coder) place(x, y, w, h int, m *motion) {
	fill(c, c.motions, x, y, w, h, *m)
	if x != c.unit.x {
		c.markLeft(x, y, h, leftPrediction)
	}
	if y != c.unit.y {
		c.markTop(x, y, w, topPrediction)
	}
	c.compensate(x, y, w, h, m)
}

// difference is mvd_coding (7.3.8.9).
func (c *coder) difference() vector {
	var v [2]int
	v[0], v[1] = int(c.Bin(atMVDGreater0)), int(c.Bin(atMVDGreater0))
	for i := range v {
		if v[i] != 0 {
			v[i] += int(c.Bin(atMVDGreater1))
		}
	}
	for i := range v {
		if v[i] == 2 {
			v[i] += c.golomb(1)
		}
		if v[i] != 0 && c.Bypass() != 0 {
			v[i] = -v[i]
		}
	}
	return vector{int16(v[0]), int16(v[1])}
}

func (c *coder) mergeUnit(x, y, w, h, part int) {
	index := 0
	if last := c.s.merges - 1; last > 0 && c.Bin(atMergeIndex) != 0 {
		index = 1
		for index < last && c.Bypass() != 0 {
			index++
		}
	}
	m := c.merged(x, y, w, h, part, index)
	if w+h == 12 && m.ref[0] >= 0 && m.ref[1] >= 0 {
		m.ref[1], m.picture[1], m.by[1] = -1, -1, vector{}
	}
	c.place(x, y, w, h, &m)
}

// near is the motion of the block at xn, yn, if a prediction block at x, y may refer to it
// (6.4.2). late is whether it is the block below the second of four, still to come.
func (c *coder) near(x, y, xn, yn int, late bool) *motion {
	u := &c.unit
	size := 1 << u.log
	if xn >= u.x && yn >= u.y && xn < u.x+size && yn < u.y+size {
		if late {
			return nil
		}
	} else if !c.available(x, y, xn, yn) {
		return nil
	}
	m := &c.motions[yn>>2*c.across4+xn>>2]
	if m.ref[0]&m.ref[1] < 0 {
		return nil // intra
	}
	return m
}

// merged is the candidate a merged block takes its motion from (8.5.3.2.2).
func (c *coder) merged(x, y, w, h, part, index int) motion {
	u, s := &c.unit, c.s
	shape := u.part
	if s.logMerge > 2 && u.log == 3 {
		x, y, w, h, part, shape = u.x, u.y, 8, 8, 0, part2Nx2N
	}
	list := &c.candidates
	n := 0
	together := func(xn, yn int) bool {
		return x>>s.logMerge == xn>>s.logMerge && y>>s.logMerge == yn>>s.logMerge
	}
	spatial := func(xn, yn int, late bool) *motion {
		if together(xn, yn) {
			return nil
		}
		return c.near(x, y, xn, yn, late)
	}
	var a1, b1 *motion
	if !(part == 1 && (shape == partNx2N || shape == partnLx2N || shape == partnRx2N)) {
		a1 = spatial(x-1, y+h-1, false)
	}
	if !(part == 1 && (shape == part2NxN || shape == part2NxnU || shape == part2NxnD)) {
		b1 = spatial(x+w-1, y-1, false)
	}
	take := func(m *motion, others ...*motion) {
		if m == nil {
			return
		}
		for _, o := range others {
			if o != nil && *o == *m {
				return
			}
		}
		list[n] = *m
		n++
	}
	take(a1)
	take(b1, a1)
	take(spatial(x+w, y-1, false), b1)
	take(spatial(x-1, y+h, shape == partNxN && part == 1), a1)
	if n < 4 {
		take(spatial(x-1, y-1, false), a1, b1)
	}
	if index < n {
		return list[index]
	}
	n = min(n, s.merges)
	if n < s.merges && s.temporal {
		m := still
		for l := range 1 + one(s.kind == sliceB) {
			if v, ok := c.temporalVector(x, y, w, h, l, 0); ok {
				m.by[l], m.ref[l], m.picture[l] = v, 0, s.slot[l][0]
			}
		}
		if m.ref != still.ref {
			list[n] = m
			n++
		}
	}
	if index < n {
		return list[index]
	}
	if s.kind == sliceB && n > 1 && n < s.merges {
		had := n
		for k := 0; k < had*(had-1) && n < s.merges; k++ {
			pair := [12][2]uint8{{0, 1}, {1, 0}, {0, 2}, {2, 0}, {1, 2}, {2, 1}, {0, 3}, {3, 0}, {1, 3}, {3, 1}, {2, 3}, {3, 2}}[k]
			a, b := &list[pair[0]], &list[pair[1]]
			if a.ref[0] >= 0 && b.ref[1] >= 0 && (a.picture[0] != b.picture[1] || a.by[0] != b.by[1]) {
				list[n] = motion{by: [2]vector{a.by[0], b.by[1]}, ref: [2]int8{a.ref[0], b.ref[1]}, picture: [2]int8{a.picture[0], b.picture[1]}}
				n++
			}
		}
	}
	if index < n {
		return list[index]
	}
	refs := s.active[0]
	if s.kind == sliceB {
		refs = min(refs, s.active[1])
	}
	ref := index - n
	if ref >= refs {
		ref = 0
	}
	m := still
	for l := range 1 + one(s.kind == sliceB) {
		m.ref[l], m.picture[l] = int8(ref), s.slot[l][ref]
	}
	return m
}

// scale stretches a vector that spans one distance in time to span another.
func scale(v vector, wanted, spanned int32) vector {
	td, tb := min(max(spanned, -128), 127), min(max(wanted, -128), 127)
	if td == 0 {
		return v
	}
	tx := (16384 + max(td, -td)>>1) / td
	factor := min(max((tb*tx+32)>>6, -4096), 4095)
	by := func(v int16) int16 {
		p := factor * int32(v)
		if p < 0 {
			return int16(max(-((-p + 127) >> 8), -32768))
		}
		return int16(min((p+127)>>8, 32767))
	}
	return vector{by(v.x), by(v.y)}
}

// predictor is what a block's vector is coded relative to (8.5.3.2.6).
func (c *coder) predictor(x, y, w, h, part, l, ref int, second bool) vector {
	s := c.s
	want := s.refs[l][ref]
	// same finds a vector to the very picture wanted, and similar one to scale.
	same := func(m *motion) (vector, bool) {
		for _, k := range [2]int{l, 1 - l} {
			if m.ref[k] >= 0 && s.refs[k][m.ref[k]].poc == want.poc {
				return m.by[k], true
			}
		}
		return vector{}, false
	}
	similar := func(m *motion) (vector, bool) {
		for _, k := range [2]int{l, 1 - l} {
			if m.ref[k] < 0 {
				continue
			}
			p := s.refs[k][m.ref[k]]
			if s.lasting[k][m.ref[k]] != s.lasting[l][ref] {
				continue
			}
			if p.poc != want.poc && !s.lasting[l][ref] {
				return scale(m.by[k], s.poc-want.poc, s.poc-p.poc), true
			}
			return m.by[k], true
		}
		return vector{}, false
	}
	var a, b vector
	var hasA, hasB bool
	sides := [2]*motion{
		c.near(x, y, x-1, y+h, c.unit.part == partNxN && part == 1),
		c.near(x, y, x-1, y+h-1, false),
	}
	for _, m := range sides {
		if m != nil && !hasA {
			a, hasA = same(m)
		}
	}
	for _, m := range sides {
		if m != nil && !hasA {
			a, hasA = similar(m)
		}
	}
	tops := [3]*motion{c.near(x, y, x+w, y-1, false), c.near(x, y, x+w-1, y-1, false), c.near(x, y, x-1, y-1, false)}
	for _, m := range tops {
		if m != nil && !hasB {
			b, hasB = same(m)
		}
	}
	if sides[0] == nil && sides[1] == nil {
		if hasB {
			a, hasA = b, true
		}
		hasB = false
		for _, m := range tops {
			if m != nil && !hasB {
				b, hasB = similar(m)
			}
		}
	}
	var list [3]vector
	n := 0
	if hasA {
		list[0] = a
		n = 1
	}
	if hasB && !(hasA && a == b) {
		list[n] = b
		n++
	}
	if n < 2 && one(second) >= n && s.temporal {
		if v, ok := c.temporalVector(x, y, w, h, l, ref); ok {
			list[n] = v
		}
	}
	return list[one(second)]
}

// temporalVector is the motion of the same place in an earlier picture (8.5.3.2.8).
func (c *coder) temporalVector(x, y, w, h, l, ref int) (vector, bool) {
	s := c.s
	from := s.refs[one(s.fromSecond)][s.collocated]
	if len(from.kept) == 0 {
		return vector{}, false
	}
	// Both places are in this row of CTBs.
	from.Await(min((y>>c.logCTB+1)<<c.logCTB, c.height))
	want, lasting := s.refs[l][ref], s.lasting[l][ref]
	try := func(x, y int) (vector, bool) {
		m := &from.kept[y>>4*from.keptAcross+x>>4]
		k := 0
		switch {
		case !m.used[0] && !m.used[1]:
			return vector{}, false
		case !m.used[0]:
			k = 1
		case m.used[1] && s.forward:
			k = l
		case m.used[1]:
			k = 1 - one(s.fromSecond)
		}
		if m.long[k] != lasting {
			return vector{}, false
		}
		spanned, wanted := from.poc-m.poc[k], s.poc-want.poc
		if lasting || spanned == wanted {
			return m.by[k], true
		}
		return scale(m.by[k], wanted, spanned), true
	}
	if xb, yb := x+w, y+h; y>>c.logCTB == yb>>c.logCTB && xb < c.width && yb < c.height {
		if v, ok := try(xb, yb); ok {
			return v, true
		}
	}
	return try(x+w/2, y+h/2)
}

// keptMotion is what later pictures need of a 16x16 block's motion. poc is the pictures it
// referred to.
type keptMotion struct {
	by         [2]vector
	poc        [2]int32
	used, long [2]bool
}

// keep stores the motion of a row of CTBs for the pictures that follow.
func (c *coder) keep(row int) {
	p := c.p
	perCTB := p.keptAcross << (c.logCTB - 4)
	for i := row * perCTB; i < min((row+1)*perCTB, len(p.kept)); i++ {
		x, y := i%p.keptAcross*16, i/p.keptAcross*16
		k := keptMotion{}
		s := c.heads[y>>c.logCTB*c.wide+x>>c.logCTB]
		m := &c.motions[y>>2*c.across4+x>>2]
		for l := range 2 {
			if s != nil && c.address[y>>c.logCTB*c.wide+x>>c.logCTB] >= 0 && m.ref[l] >= 0 {
				from := s.refs[l][m.ref[l]]
				k.by[l], k.poc[l], k.used[l], k.long[l] = m.by[l], from.poc, true, s.lasting[l][m.ref[l]]
			}
		}
		p.kept[i] = k
	}
}
