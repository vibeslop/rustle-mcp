package vp8

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// steps are what coefficients are multiplied by, the first of a block and the others.
type steps struct{ luma, second, chroma [2]int32 }

// quantizers works out the steps for each segment (14.1).
func (d *decoder) quantizers() {
	for i := range d.steps {
		index := d.index
		if d.segmented {
			if d.absolute {
				index = d.segmentIndex[i]
			} else {
				index += d.segmentIndex[i]
			}
		}
		at := func(delta int) int { return min(max(index+delta, 0), 127) }
		index = at(0)
		d.steps[i] = steps{
			luma:   [2]int32{dcSteps[at(d.deltas[0])], acSteps[index]},
			second: [2]int32{dcSteps[at(d.deltas[1])] * 2, max(acSteps[at(d.deltas[2])]*155/100, 8)},
			chroma: [2]int32{min(dcSteps[at(d.deltas[3])], 132), acSteps[at(d.deltas[4])]},
		}
	}
}

// residual is a macroblock's coefficients: 16 blocks of luma, 4 and 4 of chroma, and one of
// the first coefficients of the luma blocks. Blocks are cleared as they are used.
type residual struct {
	blocks [25][16]int16
	// ends is how many coefficients each block has, counting zeros before the last.
	ends [25]uint8
}

// Which probabilities a block uses.
const (
	afterSecond = iota
	secondOrder
	chromaBlock
	wholeLuma
)

// coefficients reads those of a macroblock (13).
func (d *decoder) coefficients(b *bitstream.Boolean, m *macroblock, x int, empty bool) {
	r := &d.residual
	above, left := &d.aboveAny[x], &d.leftAny
	hasSecond := m.mode != byParts && m.mode != split
	r.ends = [25]uint8{}
	if empty {
		m.inner = !hasSecond
		*above, *left = [9]uint8{8: above[8]}, [9]uint8{8: left[8]}
		if hasSecond {
			above[8], left[8] = 0, 0
		}
		return
	}
	s := &d.steps[0]
	if d.segmented {
		s = &d.steps[m.segment]
	}
	kind, first := wholeLuma, 0
	any := uint8(0)
	if hasSecond {
		end := tokens(b, &d.chances.tokens[secondOrder], above[8]+left[8], 0, s.second, &r.blocks[24])
		above[8], left[8] = min(end, 1), min(end, 1)
		r.ends[24], any = end, end
		kind, first = afterSecond, 1
	}
	for i := range 16 {
		a, l := &above[i&3], &left[i>>2]
		end := tokens(b, &d.chances.tokens[kind], *a+*l, first, s.luma, &r.blocks[i])
		*a = min(end, 1)
		*l = *a
		r.ends[i] = end
		any |= end
	}
	for i := 16; i < 24; i++ {
		// Contexts 4 and 5 are those of the first chroma plane, 6 and 7 of the second.
		plane := 4 + (i-16)>>2*2
		a, l := &above[plane+i&1], &left[plane+i>>1&1]
		end := tokens(b, &d.chances.tokens[chromaBlock], *a+*l, 0, s.chroma, &r.blocks[i])
		*a = min(end, 1)
		*l = *a
		r.ends[i] = end
		any |= end
	}
	m.inner = any != 0 || !hasSecond
}

var zigzag = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

// bands group the places in a block that share probabilities. After the last place nothing
// is read.
var bands = [17]uint8{0, 1, 2, 3, 6, 4, 5, 6, 6, 6, 6, 6, 6, 6, 6, 7, 0}

// large are the probabilities of the bits of a coefficient above its category's least.
var large = [6]struct {
	least int32
	bits  []uint8
}{
	{5, []uint8{159}}, {7, []uint8{165, 145}}, {11, []uint8{173, 148, 140}}, {19, []uint8{176, 155, 140, 135}},
	{35, []uint8{180, 157, 141, 134, 130}}, {67, []uint8{254, 254, 243, 230, 196, 177, 153, 140, 133, 130, 129}},
}

// tokens reads a block's coefficients, multiplied and in their places, and returns the place
// after the last, or 0 if there are none.
func tokens(b *bitstream.Boolean, chances *[8][3][11]uint8, context uint8, i int, step [2]int32, to *[16]int16) uint8 {
	p := &chances[bands[i]][context]
	if b.Read(p[0]) == 0 {
		return 0
	}
	for {
		if b.Read(p[1]) == 0 {
			if i++; i == 16 {
				return 16
			}
			p = &chances[bands[i]][0]
			continue
		}
		v := int32(1)
		next := 1
		if b.Read(p[2]) != 0 {
			next = 2
			if b.Read(p[3]) == 0 {
				v = 2
				if b.Read(p[4]) != 0 {
					v = 3 + int32(b.Read(p[5]))
				}
			} else {
				category := 0
				if b.Read(p[6]) == 0 {
					category = b.Read(p[7])
				} else {
					category = b.Read(p[8])
					category = 2 + category*2 + b.Read(p[9+category])
				}
				l := &large[category]
				v = 0
				for _, p := range l.bits {
					v = v<<1 | int32(b.Read(p))
				}
				v += l.least
			}
		}
		if b.Read(128) != 0 {
			v = -v
		}
		to[zigzag[i]] = int16(v * step[min(i, 1)])
		i++
		p = &chances[bands[i]][next]
		if i == 16 || b.Read(p[0]) == 0 {
			return uint8(i)
		}
	}
}

// spread turns the second-order block into the first coefficients of the 16 luma blocks
// (14.3).
func (r *residual) spread() {
	in := &r.blocks[24]
	if r.ends[24] == 0 {
		return
	}
	var mid [16]int32
	for i := range 4 {
		a, b := int32(in[i])+int32(in[12+i]), int32(in[4+i])+int32(in[8+i])
		c, d := int32(in[4+i])-int32(in[8+i]), int32(in[i])-int32(in[12+i])
		mid[i], mid[4+i], mid[8+i], mid[12+i] = a+b, c+d, a-b, d-c
	}
	for i := 0; i < 16; i += 4 {
		m := mid[i:][:4]
		a, b, c, d := m[0]+m[3], m[1]+m[2], m[1]-m[2], m[0]-m[3]
		r.blocks[i][0], r.blocks[i+1][0] = int16((a+b+3)>>3), int16((c+d+3)>>3)
		r.blocks[i+2][0], r.blocks[i+3][0] = int16((a-b+3)>>3), int16((d-c+3)>>3)
	}
	for i := range 16 {
		r.ends[i] = max(r.ends[i], 1)
	}
	*in = [16]int16{}
}

func clip(v int32) uint8 {
	if uint32(v) > 255 {
		return uint8(^v >> 31)
	}
	return uint8(v)
}

// add adds what a block's coefficients stand for to its prediction (14.4).
func (r *residual) add(block int, to []uint8, stride int) {
	end := r.ends[block]
	if end == 0 {
		return
	}
	in := &r.blocks[block]
	if end == 1 {
		v := (int32(in[0]) + 4) >> 3
		in[0] = 0
		if v == 0 {
			return
		}
		for y := range 4 {
			row := to[y*stride:][:4]
			row[0], row[1], row[2], row[3] = clip(int32(row[0])+v), clip(int32(row[1])+v), clip(int32(row[2])+v), clip(int32(row[3])+v)
		}
		return
	}
	// Multiplying by the square root of 2 and the cosine and sine of an eighth of a turn.
	big := func(v int32) int32 { return v + v*20091>>16 }
	small := func(v int32) int32 { return v * 35468 >> 16 }
	var mid [16]int32
	for i := range 4 {
		e, f, g, h := int32(in[i]), int32(in[4+i]), int32(in[8+i]), int32(in[12+i])
		a, b, c, d := e+g, e-g, small(f)-big(h), big(f)+small(h)
		mid[i], mid[12+i], mid[4+i], mid[8+i] = a+d, a-d, b+c, b-c
	}
	*in = [16]int16{}
	for y := range 4 {
		m := mid[4*y:][:4]
		a, b, c, d := m[0]+m[2]+4, m[0]-m[2]+4, small(m[1])-big(m[3]), big(m[1])+small(m[3])
		row := to[y*stride:][:4]
		row[0], row[3] = clip(int32(row[0])+(a+d)>>3), clip(int32(row[3])+(a-d)>>3)
		row[1], row[2] = clip(int32(row[1])+(b+c)>>3), clip(int32(row[2])+(b-c)>>3)
	}
}
