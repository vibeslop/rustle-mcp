package h264

// The order coefficients come in, as places in a block by row.
var zigzag4 = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

var zigzag8 = func() (t [64]uint8) {
	x, y, up := 0, 0, true
	for i := range t {
		t[i] = uint8(y*8 + x)
		switch {
		case up && x == 7:
			y, up = y+1, false
		case up && y == 0:
			x, up = x+1, false
		case up:
			x, y = x+1, y-1
		case y == 7:
			x, up = x+1, true
		case x == 0:
			y, up = y+1, true
		default:
			x, y = x-1, y+1
		}
	}
	return t
}()

// fourOfEight parts an 8x8 block's coefficients among four runs of 16, as CAVLC has them.
var fourOfEight = func() (t [4][16]uint8) {
	for i, at := range zigzag8 {
		t[i&3][i>>2] = at
	}
	return t
}()

// quant is what coefficients are multiplied by, in the order they come in, for each list of
// weights and QP: 64 times what the specification multiplies by, all told.
type quant struct {
	four   [6][52][16]int32
	eight  [2][52][64]int32
	parted [2][52][4][16]int32
}

func newQuant(p *pps) *quant {
	q := &quant{}
	for qp := range 52 {
		for i, at := range zigzag4 {
			for l := range q.four {
				q.four[l][qp][i] = int32(p.scaling.four[l][i]) * scaleOf4(at, qp)
			}
		}
		for i, at := range zigzag8 {
			for l := range q.eight {
				v := int32(p.scaling.eight[l][i]) * scaleOf8(at, qp)
				q.eight[l][qp][i], q.parted[l][qp][i&3][i>>2] = v, v
			}
		}
	}
	return q
}

// scaleOf4 is what the coefficient at a place of a 4x4 block is multiplied by, besides its weight
// (8.5.9): 64 times that, as with quant.
func scaleOf4(at uint8, qp int) int32 {
	kind := 2
	if x, y := at&3, at>>2; x&1 == 0 && y&1 == 0 {
		kind = 0
	} else if x&1 != 0 && y&1 != 0 {
		kind = 1
	}
	return [6][3]int32{{10, 16, 13}, {11, 18, 14}, {13, 20, 16}, {14, 23, 18}, {16, 25, 20}, {18, 29, 23}}[qp%6][kind] << (qp/6 + 2)
}

func scaleOf8(at uint8, qp int) int32 {
	kind := 5
	switch x, y := at&7, at>>3; {
	case x&3 == 0 && y&3 == 0:
		kind = 0
	case x&1 != 0 && y&1 != 0:
		kind = 1
	case x&3 == 2 && y&3 == 2:
		kind = 2
	case x&3 == 0 && y&1 != 0 || x&1 != 0 && y&3 == 0:
		kind = 3
	case x&3 == 0 && y&3 == 2 || x&3 == 2 && y&3 == 0:
		kind = 4
	}
	return [6][6]int32{{20, 18, 32, 19, 25, 24}, {22, 19, 35, 21, 28, 26}, {26, 23, 42, 24, 33, 31},
		{28, 25, 45, 26, 35, 33}, {32, 28, 51, 30, 40, 38}, {36, 32, 58, 34, 46, 43}}[qp%6][kind] << (qp / 6)
}

// spreadLuma turns the DC block of an Intra_16x16 macroblock into the first coefficient of
// each of its blocks (8.5.10).
func spreadLuma[C int16 | int32](coefs []C, dc *[16]C, scale int32) {
	var t [16]int32
	for y := range 4 {
		a, b, c, d := int32(dc[y*4]), int32(dc[y*4+1]), int32(dc[y*4+2]), int32(dc[y*4+3])
		t[y*4], t[y*4+1], t[y*4+2], t[y*4+3] = a+b+c+d, a+b-c-d, a-b-c+d, a-b+c-d
	}
	for x := range 4 {
		a, b, c, d := t[x], t[4+x], t[8+x], t[12+x]
		for y, v := range [4]int32{a + b + c + d, a + b - c - d, a - b - c + d, a - b + c - d} {
			coefs[int(blockAt[y*4+x])*16] = C((v*scale + 32) >> 6)
		}
	}
}

// add4 adds the inverse transform of 16 coefficients, and clears them (8.5.12).
func add4Go[S sample, C int16 | int32](to []S, stride int, c []C, most int32) {
	c = c[:16]
	var t [16]int32
	for y := range 4 {
		a, b, d, e := int32(c[y*4]), int32(c[y*4+1]), int32(c[y*4+2]), int32(c[y*4+3])
		p, q, r, s := a+d, a-d, b>>1-e, b+e>>1
		t[y*4], t[y*4+1], t[y*4+2], t[y*4+3] = p+s, q+r, q-r, p-s
	}
	clear(c)
	for x := range 4 {
		a, b, d, e := t[x], t[4+x], t[8+x], t[12+x]
		p, q, r, s := a+d, a-d, b>>1-e, b+e>>1
		at := to[x : x+3*stride+1]
		at[0] = clampTo[S](int32(at[0])+(p+s+32)>>6, most)
		at[stride] = clampTo[S](int32(at[stride])+(q+r+32)>>6, most)
		at[2*stride] = clampTo[S](int32(at[2*stride])+(q-r+32)>>6, most)
		at[3*stride] = clampTo[S](int32(at[3*stride])+(p-s+32)>>6, most)
	}
}

func eight(a, b, c, d, e, f, g, h int32) (int32, int32, int32, int32, int32, int32, int32, int32) {
	a0, a2, a4, a6 := a+e, a-e, c>>1-g, c+g>>1
	b0, b2, b4, b6 := a0+a6, a2+a4, a2-a4, a0-a6
	a1, a3, a5, a7 := f-d-h-h>>1, b+h-d-d>>1, h-b+f+f>>1, d+f+b+b>>1
	b1, b3, b5, b7 := a1+a7>>2, a3+a5>>2, a3>>2-a5, a7-a1>>2
	return b0 + b7, b2 + b5, b4 + b3, b6 + b1, b6 - b1, b4 - b3, b2 - b5, b0 - b7
}

// add8 is add4 for an 8x8 block (8.5.13).
func add8Go[S sample, C int16 | int32](to []S, stride int, c []C, most int32) {
	c = c[:64]
	var t [64]int32
	for y := range 8 {
		r, o := c[y*8:y*8+8:y*8+8], t[y*8:y*8+8:y*8+8]
		o[0], o[1], o[2], o[3], o[4], o[5], o[6], o[7] = eight(int32(r[0]), int32(r[1]), int32(r[2]), int32(r[3]),
			int32(r[4]), int32(r[5]), int32(r[6]), int32(r[7]))
	}
	clear(c)
	for x := range 8 {
		var v [8]int32
		v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7] = eight(t[x], t[8+x], t[16+x], t[24+x], t[32+x], t[40+x], t[48+x], t[56+x])
		at := to[x : x+7*stride+1]
		for y, v := range v {
			at[y*stride] = clampTo[S](int32(at[y*stride])+(v+32)>>6, most)
		}
	}
}

// addDC adds a block with nothing but its first coefficient, size samples each way.
func addDC[S sample, C int16 | int32](to []S, stride int, c []C, size int, most int32) {
	v := (int32(c[0]) + 32) >> 6
	c[0] = 0
	for y := range size {
		row := to[y*stride:][:size]
		for x, s := range row {
			row[x] = clampTo[S](int32(s)+v, most)
		}
	}
}

// addBlock adds block b, which has count coefficients. Its first may have come apart from
// them, with the DC block.
func (m *macroblocks) addBlock(to []byte, stride, b int, count uint8) {
	c := m.coefs[b*16:][:16]
	apart := b >= 16 || m.cur.kind == intra16
	switch {
	case count == 0 && c[0] == 0:
	case count == 0 || count == 1 && c[0] != 0 && !apart:
		addDC(to, stride, c, 4, 255)
	default:
		add4(to, stride, c)
	}
}

func (m *macroblocks) addEight(to []byte, stride, b8 int) {
	c := m.coefs[b8*64:][:64]
	i := m.cur
	at := int(zOrder[b8*4])
	n := int(i.counts[at])
	if !m.s.cabac {
		n += int(i.counts[at+1]) + int(i.counts[at+4]) + int(i.counts[at+5])
	}
	switch {
	case n == 0:
	case n == 1 && c[0] != 0:
		addDC(to, stride, c, 8, 255)
	default:
		add8(to, stride, c)
	}
}

func (m *macroblocks) addLuma() {
	i, p := m.cur, m.p
	if i.pattern&15 == 0 && i.kind != intra16 {
		return
	}
	to := p.y[m.y*16*p.strideY+m.x*16:]
	if i.eights {
		for b := range 4 {
			m.addEight(to[b>>1*8*p.strideY+b&1*8:], p.strideY, b)
		}
		return
	}
	for b, at := range zOrder {
		m.addBlock(to[int(at>>2)*4*p.strideY+int(at&3)*4:], p.strideY, b, i.counts[at])
	}
}

func (m *macroblocks) addChroma() {
	i, p := m.cur, m.p
	if i.pattern>>4 == 0 {
		return
	}
	at := m.y*8*p.strideC + m.x*8
	for plane, samples := range [2][]byte{p.u, p.v} {
		for b := range 4 {
			m.addBlock(samples[at+b>>1*4*p.strideC+b&1*4:], p.strideC, 16+plane*4+b, i.counts[16+plane*4+b])
		}
	}
}
