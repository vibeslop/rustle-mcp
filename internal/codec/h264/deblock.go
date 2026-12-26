package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec"

var alphas = [52]uint8{16: 4, 4, 5, 6, 7, 8, 9, 10, 12, 13, 15, 17, 20, 22, 25, 28, 32, 36, 40, 45, 50, 56, 63, 71, 80, 90, 101,
	113, 127, 144, 162, 182, 203, 226, 255, 255}

var betas = [52]uint8{16: 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15,
	16, 16, 17, 17, 18, 18}

// limits is how far a sample may move, for edges of strength 1 to 3 (table 8-17).
var limits = [52][3]uint8{17: {0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 1, 1}, {0, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 1},
	{1, 1, 1}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 2, 3}, {1, 2, 3}, {2, 2, 3}, {2, 2, 4}, {2, 3, 4}, {2, 3, 4}, {3, 3, 5},
	{3, 4, 6}, {3, 4, 6}, {4, 5, 7}, {4, 5, 8}, {4, 6, 9}, {5, 7, 10}, {6, 8, 11}, {6, 8, 13}, {7, 10, 14}, {8, 11, 16}, {9, 12, 18},
	{10, 13, 20}, {11, 15, 23}, {13, 17, 25}}

// filled has a bit for each 4x4 block of luma in a transform block with coefficients.
func (i *info) filled() (set uint16) {
	for b, n := range i.counts[:16] {
		if n != 0 {
			set |= 1 << b
		}
	}
	if i.eights {
		for _, at := range [4]int{0, 2, 8, 10} {
			if set>>at&0x33 != 0 {
				set |= 0x33 << at
			}
		}
	}
	return set
}

// conceal fills the macroblocks that never came with the picture before.
func (m *macroblocks) conceal(last *picture) {
	p := m.p
	if m.decoded >= len(m.infos) {
		return
	}
	if last != nil {
		last.Await(codec.Whole)
	}
	for at := range m.infos {
		if m.infos[at].slice != 0 {
			continue
		}
		p.intra[at] = true
		for l := range 2 {
			clear(p.mv[l][at*16:][:16])
			for k := range 4 {
				p.ref[l][at*4+k], p.who[l][at*4+k] = unused, -1
			}
		}
		x, y := at%m.wide, at/m.wide
		for _, plane := range [3]struct {
			size, stride int
			to           []byte
		}{{16, p.strideY, p.y}, {8, p.strideC, p.u}, {8, p.strideC, p.v}} {
			for row := range plane.size {
				from := (y*plane.size+row)*plane.stride + x*plane.size
				to := plane.to[from:][:plane.size]
				switch {
				case last == nil:
					fillWith(to, 128)
				case plane.size == 16:
					copy(to, last.y[from:])
				case &plane.to[0] == &p.u[0]:
					copy(to, last.u[from:])
				default:
					copy(to, last.v[from:])
				}
			}
		}
	}
}

// smoothRow smooths the edges between blocks of the next row of macroblocks (8.7).
func (m *macroblocks) smoothRow() {
	p, slices := m.p, m.slices
	row := m.smoothed * m.wide
	m.smoothed++
	for at := row; at < row+m.wide; at++ {
		i := &m.infos[at]
		if i.slice == 0 || int(i.slice) > len(slices) {
			continue
		}
		s := slices[i.slice-1]
		if s.unfiltered == 1 {
			continue
		}
		x, y := at%m.wide, at/m.wide
		set := i.filled()
		atY, atC := y*16*p.strideY+x*16, y*8*p.strideC+x*8
		for way := range 2 {
			// Way 0 filters the edges between columns, 1 those between rows.
			next, along, between, alongC, betweenC := at-1, p.strideY, 1, p.strideC, 1
			has := x > 0
			if way == 1 {
				next, along, between, alongC, betweenC = at-m.wide, 1, p.strideY, 1, p.strideC
				has = y > 0
			}
			for edge := range 4 {
				other, otherAt, otherSet := i, at, set
				if edge == 0 {
					if !has || m.infos[next].slice == 0 || s.unfiltered == 2 && m.infos[next].slice != i.slice {
						continue
					}
					other, otherAt = &m.infos[next], next
					otherSet = other.filled()
				} else if i.eights && edge&1 != 0 || i.whole && set == 0 {
					continue
				}
				var strength [4]uint8
				if i.isIntra() || edge == 0 && other.isIntra() {
					v := uint8(3)
					if edge == 0 {
						v = 4
					}
					strength = [4]uint8{v, v, v, v}
				} else if set|otherSet == 0 && i.whole && other.whole {
					if !m.moves(at, 0, otherAt, 0, 4) {
						continue
					}
					strength = [4]uint8{1, 1, 1, 1}
				} else {
					for k := range 4 {
						a, b := k*4+edge, k*4+(edge+3)&3
						if way == 1 {
							a, b = edge*4+k, (edge+3)&3*4+k
						}
						switch {
						case set>>a&1 != 0 || otherSet>>b&1 != 0:
							strength[k] = 2
						case (edge == 0 || !i.whole) && m.moves(at, a, otherAt, b, 4):
							strength[k] = 1
						}
					}
					if strength == [4]uint8{} {
						continue
					}
				}
				qp := (int(i.qp) + int(other.qp) + 1) >> 1
				a, b := min(max(qp+s.alpha, 0), 51), min(max(qp+s.beta, 0), 51)
				if alphas[a] != 0 && betas[b] != 0 {
					smooth(p.y, atY+edge*4*between, along, between, alphas[a], betas[b], &strength, &limits[a])
				}
				if edge&1 != 0 {
					continue
				}
				for k, plane := range [2][]byte{p.u, p.v} {
					qp := (int(i.qpc[k]) + int(other.qpc[k]) + 1) >> 1
					a, b := min(max(qp+s.alpha, 0), 51), min(max(qp+s.beta, 0), 51)
					if alphas[a] != 0 && betas[b] != 0 {
						smoothChroma(plane, atC+edge*2*betweenC, alongC, betweenC, alphas[a], betas[b], &strength, &limits[a])
					}
				}
			}
		}
	}
}

// moves is whether two blocks without coefficients move apart: from other pictures, or by
// a sample or more.
//
// tall is how far apart vertically that is, in quarters of a row.
func (m *syntax) moves(at, a, other, b int, tall int32) bool {
	p := m.p
	eightA, eightB := a>>3*2+a&3>>1, b>>3*2+b&3>>1
	a0, a1 := p.who[0][at*4+eightA], p.who[1][at*4+eightA]
	b0, b1 := p.who[0][other*4+eightB], p.who[1][other*4+eightB]
	if !(a0 == b0 && a1 == b1 || a0 == b1 && a1 == b0) {
		return true
	}
	va0, va1 := p.mv[0][at*16+a], p.mv[1][at*16+a]
	vb0, vb1 := p.mv[0][other*16+b], p.mv[1][other*16+b]
	apart := func(v, w motion) bool {
		return uint32(int32(v.x)-int32(w.x)+3) > 6 || uint32(int32(v.y)-int32(w.y)+tall-1) > uint32(2*tall-2)
	}
	straight := (a0 >= 0 && apart(va0, vb0)) || (a1 >= 0 && apart(va1, vb1))
	crossed := (a0 >= 0 && apart(va0, vb1)) || (a1 >= 0 && apart(va1, vb0))
	switch {
	case a0 == a1:
		return straight && crossed
	case a0 == b0:
		return straight
	}
	return crossed
}

func size(v int) int { return max(v, -v) }

// smoothLuma filters n samples along a luma edge of one strength. alpha, beta and limit are for
// samples of up to most.
func smoothLuma[S sample](plane []S, at, along, between, n int, strength uint8, alpha, beta, limit int, most int32) {
	for q := at; n > 0; n, q = n-1, q+along {
		p0, q0 := int(plane[q-between]), int(plane[q])
		if d := p0 - q0; d >= alpha || -d >= alpha {
			continue
		}
		p1, q1 := int(plane[q-2*between]), int(plane[q+between])
		if size(p1-p0) >= beta || size(q1-q0) >= beta {
			continue
		}
		p2, q2 := int(plane[q-3*between]), int(plane[q+2*between])
		farP, farQ := size(p2-p0) < beta, size(q2-q0) < beta
		if strength == 4 {
			near := size(p0-q0) < alpha>>2+2
			if near && farP {
				p3 := int(plane[q-4*between])
				plane[q-between] = S((p2 + 2*p1 + 2*p0 + 2*q0 + q1 + 4) >> 3)
				plane[q-2*between] = S((p2 + p1 + p0 + q0 + 2) >> 2)
				plane[q-3*between] = S((2*p3 + 3*p2 + p1 + p0 + q0 + 4) >> 3)
			} else {
				plane[q-between] = S((2*p1 + p0 + q1 + 2) >> 2)
			}
			if near && farQ {
				q3 := int(plane[q+3*between])
				plane[q] = S((p1 + 2*p0 + 2*q0 + 2*q1 + q2 + 4) >> 3)
				plane[q+between] = S((p0 + q0 + q1 + q2 + 2) >> 2)
				plane[q+2*between] = S((2*q3 + 3*q2 + q1 + q0 + p0 + 4) >> 3)
			} else {
				plane[q] = S((2*q1 + q0 + p1 + 2) >> 2)
			}
			continue
		}
		by := limit + one(farP) + one(farQ)
		d := min(max(((q0-p0)*4+p1-q1+4)>>3, -by), by)
		plane[q-between], plane[q] = clampTo[S](int32(p0+d), most), clampTo[S](int32(q0-d), most)
		if farP {
			plane[q-2*between] = S(p1 + min(max((p2+(p0+q0+1)>>1-2*p1)>>1, -limit), limit))
		}
		if farQ {
			plane[q+between] = S(q1 + min(max((q2+(p0+q0+1)>>1-2*q1)>>1, -limit), limit))
		}
	}
}

// smoothHalved is smoothLuma for chroma planes smaller than luma.
func smoothHalved[S sample](plane []S, at, along, between, n int, strength uint8, alpha, beta, limit int, most int32) {
	for q := at; n > 0; n, q = n-1, q+along {
		p0, p1, q0, q1 := int(plane[q-between]), int(plane[q-2*between]), int(plane[q]), int(plane[q+between])
		if size(p0-q0) >= alpha || size(p1-p0) >= beta || size(q1-q0) >= beta {
			continue
		}
		if strength == 4 {
			plane[q-between], plane[q] = S((2*p1+p0+q1+2)>>2), S((2*q1+q0+p1+2)>>2)
			continue
		}
		by := limit + 1
		d := min(max(((q0-p0)*4+p1-q1+4)>>3, -by), by)
		plane[q-between], plane[q] = clampTo[S](int32(p0+d), most), clampTo[S](int32(q0-d), most)
	}
}
