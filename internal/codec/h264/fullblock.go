package h264

// quants are what coefficients are multiplied by, as with quant, for more QPs, lists and orders
// than most video has. They are made when first asked for.
type quants struct {
	*pps
	// By the order they come in, that of a frame's macroblocks or a field's; list; and QP.
	four  [2][6][96]*[16]int32
	eight [2][6][96]*[64]int32
	// parted are the same as eight, in the four runs that CAVLC has.
	parted [2][6][96]*[4][16]int32
}

func newQuants(p *pps) *quants { return &quants{pps: p} }

var (
	scans4 = [2]*[16]uint8{&zigzag4, &fields4}
	scans8 = [2]*[64]uint8{&zigzag8, &fields8}
	// parted8 parts those among four runs.
	parted8 = func() (t [2][4][16]uint8) {
		for k, scan := range scans8 {
			for i, at := range scan {
				t[k][i&3][i>>2] = at
			}
		}
		return t
	}()
	// tall is the order of the DC coefficients of 4:2:2, two in a row (8.5.11.1).
	tall = [8]uint8{0, 2, 1, 4, 6, 3, 5, 7}
)

func (q *quants) of4(order, list, qp int) *[16]int32 {
	to := &q.four[order][list][qp]
	if *to == nil {
		*to = &[16]int32{}
		var weights [16]uint8 // by place
		for i, at := range zigzag4 {
			weights[at] = q.scaling.four[list][i]
		}
		for i, at := range scans4[order] {
			(*to)[i] = int32(weights[at]) * scaleOf4(at, qp)
		}
	}
	return *to
}

func (q *quants) of8(order, list, qp int) *[64]int32 {
	to := &q.eight[order][list][qp]
	if *to == nil {
		*to = &[64]int32{}
		var weights [64]uint8
		for i, at := range zigzag8 {
			weights[at] = q.scaling.eight[list][i]
		}
		for i, at := range scans8[order] {
			(*to)[i] = int32(weights[at]) * scaleOf8(at, qp)
		}
	}
	return *to
}

func (q *quants) ofParted(order, list, qp int) *[4][16]int32 {
	to := &q.parted[order][list][qp]
	if *to == nil {
		*to = &[4][16]int32{}
		for i, v := range q.of8(order, list, qp) {
			(*to)[i&3][i>>2] = v
		}
	}
	return *to
}

// countAt are the counts of the blocks on the left of and above one, -1 where there are none.
// rows is how many blocks high the plane is in a macroblock.
func (m *full[S]) countAt(plane, x, y, rows int) (left, above int, a, b *info) {
	i := m.cur
	left, above, a, b = -1, -1, i, i
	if x > 0 {
		left = int(i.counts[plane*16+y*4+x-1])
	} else {
		// Chroma of half the height has two rows for each four of luma.
		row, last := y*4/rows, 3
		if plane > 0 {
			last = m.chromaBlocks() - 1
		}
		if a = m.lefts[row]; a.slice != 0 {
			left = int(a.counts[plane*16+m.leftRow[row]*rows/4*4+last])
		}
	}
	if y > 0 {
		above = int(i.counts[plane*16+y*4+x-4])
	} else if b = m.above; b.slice != 0 {
		above = int(b.counts[plane*16+(rows-1)*4+x])
	}
	return left, above, a, b
}

// chromaBlocks is how many blocks of 4x4 are in a row of a macroblock's chroma.
func (m *full[S]) chromaBlocks() int { return m.chromaWide / 4 }

// near is the count of coefficients around a block, for CAVLC.
func (m *full[S]) near(plane, x, y, rows int) int {
	a, b, _, _ := m.countAt(plane, x, y, rows)
	switch {
	case a < 0 && b < 0:
		return 0
	case a < 0:
		return b
	case b < 0:
		return a
	}
	return (a + b + 1) >> 1
}

// coded reads coded_block_flag for a block: whether it has any coefficients.
func (m *full[S]) coded(kind, plane, x, y, rows int) bool {
	outside := one(m.cur.isIntra())
	flag := func(count int) int {
		if count < 0 {
			return outside
		}
		return one(count != 0)
	}
	context := codedAt[kind]
	if m.chroma == 3 {
		context += plane * contextsOfPlane
	}
	if kind == lumaDC || kind == chromaDC || kind == chromaTall {
		a, b := outside, outside
		if m.left.slice != 0 {
			a = int(m.left.dc >> plane & 1)
		}
		if m.above.slice != 0 {
			b = int(m.above.dc >> plane & 1)
		}
		return m.a.Bin(context+a+2*b) != 0
	}
	left, above, a, b := m.countAt(plane, x, y, rows)
	if kind == luma8 {
		// Only another block of 8x8 tells.
		if left > 0 && !a.eights && a.kind != pcm {
			left = 0
		}
		if above > 0 && !b.eights && b.kind != pcm {
			above = 0
		}
	}
	return m.a.Bin(context+flag(left)+2*flag(above)) != 0
}

// block reads one block of coefficients.
func (m *full[S]) block(to []int32, kind, plane, x, y, rows, count int, scan []uint8, by []int32) (int, error) {
	if m.s.cabac {
		if !m.coded(kind, plane, x, y, rows) {
			return 0, nil
		}
		kind += ofField * one(m.lined)
		if m.chroma == 3 {
			kind += ofPlane * plane
		}
		return readMap(&m.a, to, kind, count, scan, by), nil
	}
	near := 0
	if kind != chromaDC && kind != chromaTall {
		near = m.near(plane, x, y, rows)
	}
	n := readRuns(m.r, to, kind, near, count, scan, by)
	if n < 0 {
		return 0, errSlice
	}
	return n, nil
}

// residuals reads the macroblock's coefficients into coefs, 256 for each plane, in the order
// macroblocks has them. Those that were divided are multiplied again.
func (m *full[S]) residuals() error {
	for k := range m.lumas() {
		if err := m.readLuma(k); err != nil {
			return err
		}
	}
	i := m.cur
	if i.pattern>>4 == 0 {
		return nil
	}
	set := 3 * one(!i.isIntra())
	rows := m.chromaHigh / 4
	for plane := 1; plane < 3; plane++ {
		var dc [8]int32
		kind, scan := chromaDC, ascending[:4]
		if rows == 4 {
			kind, scan = chromaTall, tall[:]
		}
		n, err := m.block(dc[:], kind, plane, 0, 0, rows, len(scan), scan, nil)
		if err != nil {
			return err
		}
		if n > 0 {
			i.dc |= 1 << plane
			m.spreadChroma(plane, &dc, m.quant.of4(0, set+plane, m.qps[plane]+3*one(rows == 4))[0]>>2)
		}
	}
	if i.pattern>>4 != 2 {
		return nil
	}
	order := one(m.lined)
	for plane := 1; plane < 3; plane++ {
		by := m.quant.of4(order, set+plane, m.qps[plane])[1:]
		if m.plain {
			by = nil
		}
		for b := range rows * 2 {
			n, err := m.block(m.coefs[plane*256+b*16:][:16], chromaAC, plane, b&1, b>>1, rows, 15, scans4[order][1:], by)
			if err != nil {
				return err
			}
			i.counts[plane*16+b>>1*4+b&1] = uint8(n)
		}
	}
	return nil
}

func (m *full[S]) readLuma(plane int) error {
	i := m.cur
	coefs := m.coefs[plane*256:][:256]
	order, qp, between := one(m.lined), m.qps[plane], one(!i.isIntra())
	scan := scans4[order][:]
	four := m.quant.of4(order, 3*between+plane, qp)
	by := four[:]
	if m.plain {
		by = nil
	}
	kind, count := luma4, 16
	if i.kind == intra16 {
		var dc [16]int32
		n, err := m.block(dc[:], lumaDC, plane, 0, 0, 4, 16, scan, nil)
		if err != nil {
			return err
		}
		if n > 0 {
			i.dc |= 1 << plane
			if m.plain {
				for at, v := range dc {
					coefs[int(blockAt[at])*16] = v
				}
			} else {
				spreadLuma(coefs, &dc, four[0]>>2)
			}
		}
		if kind, scan, count = lumaAC, scan[1:], 15; by != nil {
			by = by[1:]
		}
	}
	counts := i.counts[plane*16:][:16]
	for b8 := range 4 {
		if i.pattern>>b8&1 == 0 {
			continue
		}
		if i.eights {
			to := coefs[b8*64:][:64]
			at := int(zOrder[b8*4])
			list := 2*plane + between
			if m.s.cabac {
				var by []int32
				if !m.plain {
					by = m.quant.of8(order, list, qp)[:]
				}
				n := 0
				// Only 4:4:4 has the flag; elsewhere the pattern says enough.
				if m.chroma != 3 || m.coded(luma8, plane, at&3, at>>2, 4) {
					n = readMap(&m.a, to, luma8+ofField*order+ofPlane*plane, 64, scans8[order][:], by)
				}
				counts[at], counts[at+1], counts[at+4], counts[at+5] = uint8(n), uint8(n), uint8(n), uint8(n)
				continue
			}
			for k := range 4 {
				at := int(zOrder[b8*4+k])
				var by []int32
				if !m.plain {
					by = m.quant.ofParted(order, list, qp)[k][:]
				}
				n := readRuns(m.r, to, luma4, m.near(plane, at&3, at>>2, 4), 16, parted8[order][k][:], by)
				if n < 0 {
					return errSlice
				}
				counts[at] = uint8(n)
			}
			continue
		}
		for b := b8 * 4; b < b8*4+4; b++ {
			at := int(zOrder[b])
			n, err := m.block(coefs[b*16:][:16], kind, plane, at&3, at>>2, 4, count, scan, by)
			if err != nil {
				return err
			}
			counts[at] = uint8(n)
		}
	}
	return nil
}

// spreadChroma turns the DC block of a chroma plane into the first coefficient of each of its
// blocks (8.5.11).
func (m *full[S]) spreadChroma(plane int, dc *[8]int32, scale int32) {
	to := m.coefs[plane*256:][:128]
	if m.plain {
		for b := range m.chromaHigh / 2 {
			to[b*16] = dc[b]
		}
		return
	}
	if m.chromaHigh == 8 {
		a, b, c, d := dc[0], dc[1], dc[2], dc[3]
		for k, v := range [4]int32{a + b + c + d, a - b + c - d, a + b - c - d, a - b - c + d} {
			to[k*16] = v * scale >> 5
		}
		return
	}
	for x := range 2 {
		at := func(y int) int32 {
			if x == 0 {
				return dc[y*2] + dc[y*2+1]
			}
			return dc[y*2] - dc[y*2+1]
		}
		a, b, c, d := at(0), at(1), at(2), at(3)
		for y, v := range [4]int32{a + b + c + d, a + b - c - d, a - b - c + d, a - b + c - d} {
			to[(y*2+x)*16] = (v*scale + 32) >> 6
		}
	}
}

// add adds what coefficients make to size samples each way, and clears them. along is the way
// that residuals add up when they are plain and predicted from (8.5.15): 0 downwards, 1 to the
// right; anything else is neither.
func (m *full[S]) add(to []S, step int, c []int32, size, along int, most int32) {
	if !m.plain {
		if size == 4 {
			add4Go(to, step, c, most)
		} else {
			add8Go(to, step, c, most)
		}
		return
	}
	for y := range size {
		for x := range size {
			switch {
			case along == 0 && y > 0:
				c[y*size+x] += c[(y-1)*size+x]
			case along == 1 && x > 0:
				c[y*size+x] += c[y*size+x-1]
			}
			to[y*step+x] = clampTo[S](int32(to[y*step+x])+c[y*size+x], most)
		}
	}
	clear(c)
}

// addPlain is add for a plane's blocks together: residuals add up through all of them.
func (m *full[S]) addPlain(plane, wide, high, along int, place func(b int) (x, y int)) {
	c := m.coefs[plane*256:][:wide*high]
	var all [256]int32
	for b := range wide * high / 16 {
		x, y := place(b)
		for k, v := range c[b*16:][:16] {
			all[(y*4+k>>2)*wide+x*4+k&3] = v
		}
	}
	clear(c)
	to, step, most := m.planes[plane][m.origins[plane]:], m.steps[plane], m.tools[one(plane > 0)].most
	for y := range high {
		for x := range wide {
			at := y*wide + x
			if along == 0 && y > 0 {
				all[at] += all[at-wide]
			} else if along == 1 && x > 0 {
				all[at] += all[at-1]
			}
			to[y*step+x] = clampTo[S](int32(to[y*step+x])+all[at], most)
		}
	}
}

// addLuma adds the residual of a plane predicted whole; along is as with add.
func (m *full[S]) addLuma(plane, along int) {
	i := m.cur
	if i.pattern&15 == 0 && i.kind != intra16 {
		return
	}
	if m.plain && along < 2 {
		m.addPlain(plane, 16, 16, along, func(b int) (x, y int) { return int(zOrder[b] & 3), int(zOrder[b] >> 2) })
		return
	}
	if i.eights {
		for b := range 4 {
			m.addEight(plane, b, along)
		}
		return
	}
	for b := range 16 {
		m.addFour(plane, b, along)
	}
}

func (m *full[S]) addFour(plane, b, along int) {
	at := int(zOrder[b])
	c := m.coefs[plane*256+b*16:][:16]
	if m.cur.counts[plane*16+at] == 0 && c[0] == 0 {
		return
	}
	to := m.planes[plane][m.origins[plane]+at>>2*4*m.steps[plane]+at&3*4:]
	m.add(to, m.steps[plane], c, 4, along, m.tools[one(plane > 0)].most)
}

func (m *full[S]) addEight(plane, b, along int) {
	if m.cur.pattern>>b&1 == 0 {
		return
	}
	to := m.planes[plane][m.origins[plane]+b>>1*8*m.steps[plane]+b&1*8:]
	m.add(to, m.steps[plane], m.coefs[plane*256+b*64:][:64], 8, along, m.tools[one(plane > 0)].most)
}

// addChroma adds the residuals of the chroma planes that aren't coded as luma is.
func (m *full[S]) addChroma(along int) {
	i := m.cur
	if i.pattern>>4 == 0 || m.chroma == 3 {
		return
	}
	for plane := 1; plane < 3; plane++ {
		if m.plain && along < 2 {
			m.addPlain(plane, m.chromaWide, m.chromaHigh, along, func(b int) (x, y int) { return b & 1, b >> 1 })
			continue
		}
		for b := range m.chromaHigh / 2 {
			c := m.coefs[plane*256+b*16:][:16]
			if i.counts[plane*16+b>>1*4+b&1] == 0 && c[0] == 0 {
				continue
			}
			to := m.planes[plane][m.origins[plane]+b>>1*4*m.steps[plane]+b&1*4:]
			m.add(to, m.steps[plane], c, 4, along, m.tools[1].most)
		}
	}
}

// rebuildSmall predicts and rebuilds a plane of an Intra_4x4 or Intra_8x8 macroblock.
func (m *full[S]) rebuildSmall(k int) {
	i, plane, gray := m.cur, m.planes[k], m.gray[one(k > 0)]
	left, above, corner, right := m.leftUsable, m.usable(m.above), m.usable(m.corner), m.usable(m.right)
	origin, step := m.origins[k], m.steps[k]
	if i.eights {
		for b := range 4 {
			x, y := b&1, b>>1
			hasCorner := [4]bool{corner, above, left[0], true}[b]
			hasRight := [4]bool{above, right, true, false}[b]
			mode := int(i.modes[y*8+x*2])
			if at := origin + y*8*step + x*8; m.plain && m.s.crooked && mode < 2 {
				flatten(plane, at, step, 8, 8, mode, gray, left[y] || x > 0, above || y > 0)
			} else {
				predict8(plane, at, step, mode, gray, left[y] || x > 0, above || y > 0, hasCorner, hasRight)
			}
			m.addEight(k, b, mode)
		}
		return
	}
	for b, place := range zOrder {
		x, y := int(place&3), int(place>>2)
		var hasRight bool
		switch {
		case y == 0 && x < 3:
			hasRight = above
		case y == 0:
			hasRight = right
		default:
			hasRight = x < 3 && blockAt[(y-1)*4+x+1] < uint8(b)
		}
		mode := int(i.modes[place])
		predict4(plane, origin+y*4*step+x*4, step, mode, gray, left[y>>1] || x > 0, above || y > 0, hasRight)
		m.addFour(k, b, mode)
	}
}

// predictChroma predicts both chroma planes (8.3.4).
func (m *full[S]) predictChroma(mode int) {
	left, above := m.leftUsable, m.usable(m.above)
	for k := 1; k < 3; k++ {
		plane, at, step := m.planes[k], m.origins[k], m.steps[k]
		if mode != 0 {
			flatten(plane, at, step, m.chromaWide, m.chromaHigh, [4]int{2, 1, 0, 3}[mode], m.gray[1], left[0] && left[1], above)
			continue
		}
		// Each block has its own mean. Some look one way first: those of the top right look
		// above, those of the left below the first to the left.
		for b := range m.chromaHigh / 2 {
			x, y := b&1*4, b>>1*4
			has := [2]bool{left[y*2/m.chromaHigh], above}
			sums := [2]int{}
			for i := range 4 {
				if has[0] {
					sums[0] += int(plane[at+(y+i)*step-1])
				}
				if above {
					sums[1] += int(plane[at-step+x+i])
				}
			}
			if has[0] && has[1] {
				if x > 0 && y == 0 {
					has[0] = false
				} else if x == 0 && y > 0 {
					has[1] = false
				}
			}
			v := m.gray[1]
			switch {
			case has[0] && has[1]:
				v = (sums[0] + sums[1] + 4) >> 3
			case has[0]:
				v = (sums[0] + 2) >> 2
			case has[1]:
				v = (sums[1] + 2) >> 2
			}
			for i := range 4 {
				fillWith(plane[at+(y+i)*step+x:][:4], S(v))
			}
		}
	}
}
