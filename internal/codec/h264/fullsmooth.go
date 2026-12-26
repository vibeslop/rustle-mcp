package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec"

// smoothBand smooths the edges between blocks of the next row of macroblocks, or of pairs (8.7).
func (m *full[S]) smoothBand() {
	lined := m.part != wholeFrame
	band := m.smoothed
	m.smoothed++
	rows := 1 + one(m.pairs)
	for x := range m.wide {
		for k := range rows {
			y := band*rows + k
			if lined {
				y = band*2 + int(m.part-topField)
			}
			m.smooth(y*m.wide + x)
		}
	}
	switch {
	case !m.last:
	case m.pairs || lined:
		// The next edges change the last three rows of each field.
		m.p.Reach((band+1)*32 - 8)
	default:
		m.p.Reach((band+1)*16 - 4)
	}
	if m.last && (band+1)*rows<<one(lined) >= m.high {
		m.p.Reach(codec.Whole)
	}
}

// smooth smooths a macroblock's edges.
func (m *full[S]) smooth(at int) {
	i, wide := &m.infos[at], m.wide
	if i.slice == 0 || int(i.slice) > len(m.slices) {
		return
	}
	s := m.slices[i.slice-1]
	if s.unfiltered == 1 {
		return
	}
	reaches := func(other int) bool {
		o := m.infos[other].slice
		return o != 0 && (s.unfiltered != 2 || o == i.slice)
	}
	x, y := at%wide, at/wide
	set := i.filled()
	lower := y & 1
	top := at - lower*wide // of the pair
	if x > 0 && reaches(at-1) {
		if s.pairs && m.infos[top-1].lined != i.lined {
			m.smoothMixed(s, at, top-1, set)
		} else {
			other := &m.infos[at-1]
			strength := m.strengths(at, at-1, 0, 0, 4, set, other.filled(), 4)
			m.smoothEdge(s, i, other, at, 0, 0, i.lined, &strength)
		}
	}
	inside := !i.whole || set != 0 || i.isIntra()
	if inside {
		for edge := 1; edge < 4; edge++ {
			if i.eights && edge&1 != 0 {
				continue
			}
			strength := m.strengths(at, at, 0, edge, 4, set, set, 3)
			m.smoothEdge(s, i, i, at, 0, edge, i.lined, &strength)
		}
	}
	above := -1
	switch {
	case s.lined():
		above = at - 2*wide
	case !s.pairs:
		above = at - wide
	case !i.lined && lower == 1:
		above = top
	case y < 2:
	case !i.lined && m.infos[top-2*wide].lined:
		// Each field of this frame's rows is next to one of the macroblocks above.
		for field := range 2 {
			if other := top - (2-field)*wide; reaches(other) {
				strength := m.strengths(at, other, 1, 0, 4, set, m.infos[other].filled(), 3)
				m.smoothEdge(s, i, &m.infos[other], at, 1, -field, true, &strength)
			}
		}
	case i.lined && lower == 0 && m.infos[top-2*wide].lined:
		above = top - 2*wide
	default:
		above = top - wide
	}
	if above >= 0 && reaches(above) {
		other := &m.infos[above]
		strength := m.strengths(at, above, 1, 0, 4, set, other.filled(), uint8(4-one(i.lined || other.lined)))
		m.smoothEdge(s, i, other, at, 1, 0, i.lined, &strength)
	}
	if inside {
		for edge := 1; edge < 4; edge++ {
			if i.eights && edge&1 != 0 && m.chroma != 2 {
				continue
			}
			strength := m.strengths(at, at, 1, edge, 4, set, set, 3)
			m.smoothEdge(s, i, i, at, 1, edge, i.lined, &strength)
		}
	}
}

// strengths are how much an edge is smoothed, for each four samples of it: way 0 is one between
// columns, 1 between rows. most is for intra macroblocks (8.7.2.1).
func (m *full[S]) strengths(at, other, way, edge, count int, set, otherSet uint16, most uint8) (strength [4]uint8) {
	i, o := &m.infos[at], &m.infos[other]
	if i.isIntra() || o.isIntra() {
		return [4]uint8{most, most, most, most}
	}
	tall := int32(4)
	if i.lined {
		tall = 2
	}
	for k := range count {
		a, b := k*4+edge, k*4+(edge+3)&3
		if way == 1 {
			a, b = edge*4+k, (edge+3)&3*4+k
		}
		switch {
		case set>>a&1 != 0 || otherSet>>b&1 != 0:
			strength[k] = 2
		case i.lined != o.lined || m.moves(at, a, other, b, tall):
			strength[k] = 1
		}
	}
	return strength
}

// limitsOf are a filter's thresholds for a plane, between two macroblocks; alpha is 0 if there is
// nothing to do.
func (m *full[S]) limitsOf(s *slice, plane int, i, o *info) (alpha, beta int, limit [3]uint8, shift int) {
	qp := int(i.qp) + int(o.qp)
	if plane > 0 {
		qp = int(i.qpc[plane-1]) + int(o.qpc[plane-1])
	}
	qp = (qp + 1) >> 1
	a, b := min(max(qp+s.alpha, 0), 51), min(max(qp+s.beta, 0), 51)
	shift = m.depths[one(plane > 0)] - 8
	if betas[b] == 0 {
		return 0, 0, limit, shift
	}
	return int(alphas[a]) << shift, int(betas[b]) << shift, limits[a], shift
}

// smoothEdge filters the edge between i and o, or one inside i, in all planes. lined is whether
// rows are a field's; the edge of a frame's macroblock with the field that starts a row further
// down is -1.
func (m *full[S]) smoothEdge(s *slice, i, o *info, at, way, edge int, lined bool, strength *[4]uint8) {
	if *strength == [4]uint8{} {
		return
	}
	for plane := range m.planes {
		if plane > 0 && m.chroma == 0 {
			break
		}
		origin, step := m.locate(plane, at, i.lined)
		count, apart := 4, edge*4 // samples for each strength, and where the edge is
		halved := plane > 0 && m.chroma != 3
		if halved {
			high := m.chromaHigh
			if way == 0 {
				if edge&1 != 0 {
					continue
				}
				count, apart = high/4, edge*2
			} else {
				count = 2
				if high == 8 {
					if edge > 0 && edge&1 != 0 {
						continue
					}
					apart = edge * 2
				}
			}
		} else if edge > 0 && edge&1 != 0 && i.eights {
			continue
		}
		alpha, beta, limit, shift := m.limitsOf(s, plane, i, o)
		if alpha == 0 {
			continue
		}
		if lined && !i.lined {
			origin, step, apart = origin+max(-edge, 0)*step, 2*step, 0
		}
		q, along, between := origin+apart, step, 1
		if way == 1 {
			q, along, between = origin+apart*step, 1, step
		}
		most := m.tools[one(plane > 0)].most
		for k, v := range strength {
			if v == 0 {
				continue
			}
			by := int(limit[min(v, 3)-1]) << shift
			if halved {
				smoothHalved(m.planes[plane], q+k*count*along, along, between, count, v, alpha, beta, by, most)
			} else {
				smoothLuma(m.planes[plane], q+k*4*along, along, between, 4, v, alpha, beta, by, most)
			}
		}
	}
}

// smoothMixed filters the edge on the left of a macroblock where the pair there is of fields and
// this one isn't, or the reverse: each row has a neighbour of its own.
func (m *full[S]) smoothMixed(s *slice, at, pair int, set uint16) {
	i := &m.infos[at]
	lower := at / m.wide & 1
	var sets [2]uint16
	for k := range sets {
		sets[k] = m.infos[pair+k*m.wide].filled()
	}
	// beside is which of the pair is next to a row of luma, and which row of it.
	beside := func(row int) (which, there int) {
		if i.lined {
			row = 2*row + lower
			return row >> 4, row & 15
		}
		row += 16 * lower
		return row & 1, row >> 1
	}
	for plane := range m.planes {
		if plane > 0 && m.chroma == 0 {
			break
		}
		origin, step := m.locate(plane, at, i.lined)
		high, halved := 16, plane > 0 && m.chroma != 3
		if halved {
			high = m.chromaHigh
		}
		most := m.tools[one(plane > 0)].most
		for row := range high {
			luma := row
			if high == 8 {
				if luma = 2 * row; !i.lined {
					luma = row>>1*4 + row&1
				}
			}
			which, there := beside(luma)
			o := &m.infos[pair+which*m.wide]
			strength := uint8(1)
			if i.isIntra() || o.isIntra() {
				strength = 4
			} else if set>>(luma>>2*4)&1 != 0 || sets[which]>>(there>>2*4+3)&1 != 0 {
				strength = 2
			}
			alpha, beta, limit, shift := m.limitsOf(s, plane, i, o)
			if alpha == 0 {
				continue
			}
			by := int(limit[min(strength, 3)-1]) << shift
			if halved {
				smoothHalved(m.planes[plane], origin+row*step, step, 1, 1, strength, alpha, beta, by, most)
			} else {
				smoothLuma(m.planes[plane], origin+row*step, step, 1, 1, strength, alpha, beta, by, most)
			}
		}
	}
}
