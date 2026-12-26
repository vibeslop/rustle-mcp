package vp9

// counts are how often each decision went each way in a frame. After it, the probabilities it
// started with move towards them (8.4).
type counts struct {
	partition     [16][4]uint32
	mode          [4][10]uint32
	chroma        [10][10]uint32
	skip          [3][2]uint32
	inter         [4][2]uint32
	compound      [5][2]uint32
	pair          [5][2]uint32
	single        [5][2][2]uint32
	size          [4][2][4]uint32
	motion        [7][4]uint32
	filter        [4][3]uint32
	joint         [4]uint32
	sign          [2][2]uint32
	class         [2][11]uint32
	small         [2][2]uint32
	bits          [2][10][2]uint32
	smallFraction [2][2][4]uint32
	fraction      [2][4]uint32
	smallEighth   [2][2]uint32
	eighth        [2][2]uint32
	tokens        [4][2][2][6][6][3]uint32
	more          [4][2][2][6][6][2]uint32
}

var (
	partitionTree = []int8{0, 2, -1, 4, -2, -3}
	modeTree      = []int8{0, 2, -9, 4, -1, 6, 8, 12, -2, 10, -4, -5, -3, 14, -8, 16, -6, -7}
	segmentTree   = []int8{2, 4, 6, 8, 10, 12, 0, -1, -2, -3, -4, -5, -6, -7}
	sizeTree      = [4][]int8{1: {0, -1}, 2: {0, 2, -1, -2}, 3: {0, 2, -1, 4, -2, -3}}
	motionTree    = []int8{-2, 2, 0, 4, -1, -3}
	filterTree    = []int8{0, 2, -1, -2}
	fourTree      = []int8{0, 2, -1, 4, -2, -3} // how joints and fractions are told apart
	classTree     = []int8{0, 2, -1, 4, 6, 8, -2, -3, 10, 12, -4, -5, -6, 14, 16, 18, -7, -8, -9, -10}
)

func moved(p uint8, zeros, ones, enough, by uint32) uint8 {
	n := zeros + ones
	if n == 0 {
		return p
	}
	seen := min(max((zeros*256+n>>1)/n, 1), 255)
	by = by * min(n, enough) / enough
	return uint8((uint32(p)*(256-by) + seen*by + 128) >> 8)
}

func decision(p *uint8, n *[2]uint32) { *p = moved(*p, n[0], n[1], 20, 128) }

func decisions(t []int8, p []uint8, n []uint32) { follow(t, 0, p, n) }

func follow(t []int8, i int, p []uint8, n []uint32) uint32 {
	var sides [2]uint32
	for side := range sides {
		if next := t[i+side]; next <= 0 {
			sides[side] = n[-next]
		} else {
			sides[side] = follow(t, int(next), p, n)
		}
	}
	p[i>>1] = moved(p[i>>1], sides[0], sides[1], 20, 128)
	return sides[0] + sides[1]
}

// adapt moves the probabilities the frame started with towards what was counted in it.
func (c *coder) adapt(from *chances, afterKey bool) {
	h, p, n := c.h, &c.chances, &c.counts
	skip, size := p.skip, p.size
	*p = *from
	by := uint32(112)
	if !h.intra && afterKey {
		by = 128
	}
	for size := range p.tokens {
		for i := range 2 {
			for j := range 2 {
				for k := range 6 {
					for l := range contexts(k) {
						q, t, m := &p.tokens[size][i][j][k][l], &n.tokens[size][i][j][k][l], &n.more[size][i][j][k][l]
						q[0] = moved(q[0], m[0], m[1], 24, by)
						q[1] = moved(q[1], t[0], t[1]+t[2], 24, by)
						q[2] = moved(q[2], t[1], t[2], 24, by)
					}
				}
			}
		}
	}
	if h.intra {
		p.skip, p.size = skip, size
		return
	}
	for i := range p.inter {
		decision(&p.inter[i], &n.inter[i])
	}
	for i := range p.compound {
		decision(&p.compound[i], &n.compound[i])
		decision(&p.pair[i], &n.pair[i])
		decision(&p.single[i][0], &n.single[i][0])
		decision(&p.single[i][1], &n.single[i][1])
	}
	for i := range p.motion {
		decisions(motionTree, p.motion[i][:], n.motion[i][:])
	}
	for i := range p.mode {
		decisions(modeTree, p.mode[i][:], n.mode[i][:])
	}
	for i := range p.chroma {
		decisions(modeTree, p.chroma[i][:], n.chroma[i][:])
	}
	for i := range p.partition {
		decisions(partitionTree, p.partition[i][:], n.partition[i][:])
	}
	for i := range p.skip {
		decision(&p.skip[i], &n.skip[i])
	}
	if h.filter == switchable {
		for i := range p.filter {
			decisions(filterTree, p.filter[i][:], n.filter[i][:])
		}
	}
	if c.sizes == selected {
		for size := 1; size < 4; size++ {
			for i := range p.size[size] {
				decisions(sizeTree[size], p.size[size][i][:], n.size[size][i][:])
			}
		}
	}
	decisions(fourTree, p.joint[:], n.joint[:])
	for i := range 2 {
		decision(&p.sign[i], &n.sign[i])
		decisions(classTree, p.class[i][:], n.class[i][:])
		decision(&p.small[i], &n.small[i])
		for j := range p.bits[i] {
			decision(&p.bits[i][j], &n.bits[i][j])
		}
		for j := range p.smallFraction[i] {
			decisions(fourTree, p.smallFraction[i][j][:], n.smallFraction[i][j][:])
		}
		decisions(fourTree, p.fraction[i][:], n.fraction[i][:])
		if h.eighths {
			decision(&p.smallEighth[i], &n.smallEighth[i])
			decision(&p.eighth[i], &n.eighth[i])
		}
	}
}
