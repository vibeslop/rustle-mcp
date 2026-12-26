package vp9

// The order in which a transform's coefficients come, by its size and how its mode turns
// them, and for each the two before it that its context depends on.
type order struct {
	scan []uint16
	near [][2]uint16
}

// Which way a transform goes: a cosine transform, or a sine one down, across or both.
const (
	cosines = iota
	sineDown
	sineAcross
	sines
)

var orders = func() (all [4][4]order) {
	for size, scans := range [4][3][]uint16{
		{scan4[:], scanRow4[:], scanCol4[:]},
		{scan8[:], scanRow8[:], scanCol8[:]},
		{scan16[:], scanRow16[:], scanCol16[:]},
		{scan32[:], scan32[:], scan32[:]},
	} {
		side := 4 << size
		for way := range 4 {
			o := &all[size][way]
			o.scan = scans[way%3]
			o.near = make([][2]uint16, len(o.scan)+1)
			for i, at := range o.scan[1:] {
				above, left := int(at)-side, int(at)-1
				switch y, x := int(at)/side, int(at)%side; {
				case y == 0 || x > 0 && way == sineDown && size < 3:
					above = left
				case x == 0 || way == sineAcross && size < 3:
					left = above
				}
				o.near[i+1] = [2]uint16{uint16(above), uint16(left)}
			}
		}
	}
	return all
}()

// bands are the groups of coefficients that share probabilities, by place in the order.
var bands = func() (all [2][1024]uint8) {
	for i := range all[0] {
		small, large := 5, 5
		switch {
		case i < 1:
			small, large = 0, 0
		case i < 3:
			small, large = 1, 1
		case i < 6:
			small, large = 2, 2
		case i < 10:
			small, large = 3, 3
		case i < 13:
			small, large = 4, 4
		case i < 21:
			large = 4
		}
		all[0][i], all[1][i] = uint8(small), uint8(large)
	}
	return all
}()

// tails are the probabilities of the larger values, by that of a value above one (9.3.2).
var tails = func() (all [256][8]uint8) {
	for p := 1; p < 256; p++ {
		x := (p - 1) / 2
		all[p] = pareto[x]
		if p&1 == 0 {
			for i := range all[p] {
				all[p][i] = uint8((int(pareto[x][i]) + int(pareto[x+1][i])) >> 1)
			}
		}
	}
	return all
}()

// Values above four come as a class and as many bits as it needs, each with its probability.
var classes = [6]struct {
	base int
	bits []uint8
}{
	{5, []uint8{159}},
	{7, []uint8{165, 145}},
	{11, []uint8{173, 148, 140}},
	{19, []uint8{176, 155, 140, 135}},
	{35, []uint8{180, 157, 141, 134, 130}},
	{67, []uint8{254, 254, 254, 252, 249, 243, 230, 196, 177, 153, 140, 133, 130, 129}},
}

// residual predicts the block and adds the differences that were coded, a transform at a
// time (6.4.21). It reports whether there were any.
func (c *coder) residual(b *block) bool {
	coded := false
	size := max(b.size, square8)
	for plane := range 3 {
		transform, subX, subY := b.transform, 0, 0
		part := size
		if plane > 0 {
			subX, subY = c.h.subX, c.h.subY
			part = chromaSizes[size][subX][subY]
			if part == invalid {
				c.bad = true
				return false
			}
			transform = min(transform, fitting[part])
			if b.size < square8 {
				transform = 0
			}
		}
		w, h := wide4[part], high4[part]
		x, y := c.column*8>>subX, c.row*8>>subY
		// Where the frame ends, in fours of samples from the block's start.
		endX, endY := (c.columns*8>>subX-x)>>2, (c.rows*8>>subY-y)>>2
		if b.inter && !c.parse {
			c.compensate(b, plane, x, y, w, h, endX, endY)
		}
		above, left := c.aboveCoded[plane][x>>2:], c.leftCoded[plane][y>>2&(15>>subY):]
		above, left = above[:min(w, len(above))], left[:h]
		if b.skip {
			clear(above)
			clear(left)
			if b.inter || c.parse {
				continue
			}
		}
		step := 1 << transform
		stride := c.p.strides[plane]
		samples := c.p.planes[plane]
		lastX, lastY := min(w, endX), min(h, endY)
		for j := 0; j < lastY; j += step {
			for i := 0; i < lastX; i += step {
				px, py := x+4*i, y+4*j
				mode := b.chroma
				if plane == 0 {
					mode = b.mode
					if b.size < square8 {
						mode = b.quarters[j*2+i]
					}
				}
				if !b.inter && !c.parse {
					c.surround(plane, px, py, transform, mode, c.left != nil || i > 0, c.row > 0 || j > 0, i+step < w)
				}
				if b.skip {
					continue
				}
				way := cosines
				if plane == 0 && transform < 3 && !c.h.lossless && !b.inter {
					way = int(modeTransform[mode])
				}
				aboveHere, leftHere := above[i:min(i+step, len(above))], left[j:min(j+step, len(left))]
				ctx := anySet(aboveHere) + anySet(leftHere)
				n, extent := c.tokens(b, plane, transform, way, ctx)
				some := uint8(0)
				if n > 0 {
					some, coded = 1, true
					if !c.parse {
						c.reconstruct(samples[py*stride+px:], stride, int(transform), way, n, extent)
					} else {
						clear(c.coefficients[:16<<(2*transform)])
					}
				}
				for k := range aboveHere {
					aboveHere[k] = some
					if i+k >= endX {
						aboveHere[k] = 0
					}
				}
				for k := range leftHere {
					leftHere[k] = some
					if j+k >= endY {
						leftHere[k] = 0
					}
				}
			}
		}
		if !b.skip {
			// Transforms wholly outside the frame have none.
			if lastX < w {
				clear(above[min((lastX+step-1)&^(step-1), len(above)):])
			}
			if lastY < h {
				clear(left[min((lastY+step-1)&^(step-1), len(left)):])
			}
		}
	}
	return coded
}

func anySet(coded []uint8) int {
	var a uint8
	for _, v := range coded {
		a |= v
	}
	return int(a)
}

// tokens reads the coefficients of a transform (6.4.24), scaled for it. It returns how many
// places of the order were read, and the bits that are set in any place with a coefficient.
func (c *coder) tokens(b *block, plane int, transform uint8, way, ctx int) (int, int) {
	o := &orders[transform][way]
	scan, near := o.scan, o.near
	kind := min(plane, 1)
	chances := &c.chances.tokens[transform][kind][boolToInt(b.inter)]
	counts, more := &c.counts.tokens[transform][kind][boolToInt(b.inter)], &c.counts.more[transform][kind][boolToInt(b.inter)]
	band := &bands[min(transform, 1)]
	steps := &c.steps[b.segment][kind]
	step := int(steps[0])
	half := 0
	if transform == 3 {
		half = 1
	}
	energy := &c.energy
	d := &c.b
	extent := 0
	i := 0
	for i < len(scan) {
		at := band[i]
		p := &chances[at][ctx]
		bit := d.Read(p[0])
		more[at][ctx][bit]++
		if bit == 0 {
			break
		}
		for d.Read(p[1]) == 0 {
			counts[at][ctx][0]++
			energy[scan[i]&1023] = 0
			step = int(steps[1])
			i++
			if i == len(scan) {
				return i, extent
			}
			ctx = int(1+energy[near[i][0]&1023]+energy[near[i][1]&1023]) >> 1
			at = band[i]
			p = &chances[at][ctx]
		}
		place := int(scan[i]) & 1023
		value := 1
		if d.Read(p[2]) == 0 {
			counts[at][ctx][1]++
			energy[place] = 1
		} else {
			counts[at][ctx][2]++
			value, energy[place] = c.large(&tails[p[2]])
		}
		value = value * step >> half
		if d.Read(128) != 0 {
			value = -value
		}
		c.coefficients[place] = int32(value)
		extent |= place
		step = int(steps[1])
		i++
		if i < len(scan) {
			ctx = int(1+energy[near[i][0]&1023]+energy[near[i][1]&1023]) >> 1
		}
	}
	return i, extent
}

// large reads a value above one, and returns it with its weight in later contexts.
func (c *coder) large(p *[8]uint8) (int, uint8) {
	d := &c.b
	if d.Read(p[0]) == 0 {
		if d.Read(p[1]) == 0 {
			return 2, 2
		}
		return 3 + d.Read(p[2]), 3
	}
	class, energy := 0, uint8(4)
	if d.Read(p[3]) == 0 {
		class = d.Read(p[4])
	} else {
		energy = 5
		class = 2 + 2*d.Read(p[5])
		class += d.Read(p[6+(class-2)/2])
	}
	value := 0
	if class == 5 {
		for range c.h.depth - 8 {
			value = value<<1 | d.Read(255)
		}
	}
	k := &classes[class]
	for _, p := range k.bits {
		value = value<<1 | d.Read(p)
	}
	return k.base + value, energy
}
