package vp8

// workStride is the width of the room a macroblock is predicted by parts in: its left
// neighbours, itself, and four more above to the right.
const workStride = 21

// neighbours returns the n samples to the left of a block and those above it with their
// corner first (12.2). Outside the frame they are 129 to the left and 127 above.
func neighbours(plane []uint8, stride, x, y, n int, left, above []uint8) {
	at := y*stride + x
	if x > 0 {
		for i := range n {
			left[i] = plane[at-1+i*stride]
		}
	} else {
		for i := range n {
			left[i] = 129
		}
	}
	switch {
	case y == 0:
		for i := range n + 1 {
			above[i] = 127
		}
	case x == 0:
		above[0] = 129
		copy(above[1:n+1], plane[at-stride:])
	default:
		copy(above[:n+1], plane[at-stride-1:])
	}
}

// intra makes a macroblock from its neighbours and coefficients.
func (d *decoder) intra(m *macroblock, x, y int) {
	r := &d.residual
	plane, stride := d.now.planes[0], d.now.strides[0]
	if m.mode == byParts {
		d.byParts(plane, stride, 16*x, 16*y)
	} else {
		r.spread()
		at := 16 * (y*stride + x)
		d.whole(m.mode, plane, stride, 16*x, 16*y, 16)
		for i := range 16 {
			r.add(i, plane[at+i>>2*4*stride+i&3*4:], stride)
		}
	}
	for i := range 2 {
		plane, stride := d.now.planes[1+i], d.now.strides[1+i]
		d.whole(m.chroma, plane, stride, 8*x, 8*y, 8)
		d.addChroma(i, plane[8*(y*stride+x):], stride)
	}
}

func (d *decoder) addChroma(i int, to []uint8, stride int) {
	for k := range 4 {
		d.residual.add(16+4*i+k, to[k>>1*4*stride+k&1*4:], stride)
	}
}

// whole predicts a square of n samples a side in one of the first four ways.
func (d *decoder) whole(mode uint8, plane []uint8, stride, x, y, n int) {
	var left [16]uint8
	var above [17]uint8
	neighbours(plane, stride, x, y, n, left[:], above[:])
	to := plane[y*stride+x:]
	fill := func(row []uint8, v uint8) {
		for i := range row {
			row[i] = v
		}
	}
	switch mode {
	case average:
		sum, count := 0, 0
		if x > 0 {
			for _, v := range left[:n] {
				sum += int(v)
			}
			count += n
		}
		if y > 0 {
			for _, v := range above[1 : n+1] {
				sum += int(v)
			}
			count += n
		}
		v := uint8(128)
		if count > 0 {
			v = uint8((sum + count/2) / count)
		}
		for i := range n {
			fill(to[i*stride:][:n], v)
		}
	case vertical:
		for i := range n {
			copy(to[i*stride:][:n], above[1:])
		}
	case horizontal:
		for i := range n {
			fill(to[i*stride:][:n], left[i])
		}
	case gradient:
		for i := range n {
			base := int32(left[i]) - int32(above[0])
			for k, v := range above[1 : n+1] {
				to[i*stride+k] = clip(base + int32(v))
			}
		}
	}
}

// byParts makes a macroblock's luma 4x4 samples at a time, each from those before it. It
// does so aside, where the samples outside the frame can have their values.
func (d *decoder) byParts(plane []uint8, stride, x, y int) {
	w := &d.work
	var left [16]uint8
	neighbours(plane, stride, x, y, 16, left[:], w[:])
	for i, v := range left {
		w[(i+1)*workStride] = v
	}
	// The parts at the right edge all use the four samples above and to the right of the
	// macroblock, as those further down aren't decoded yet.
	right := [4]uint8{127, 127, 127, 127}
	if y > 0 {
		if row := plane[(y-1)*stride:][:stride]; x+16 < stride {
			copy(right[:], row[x+16:])
		} else {
			v := row[x+15]
			right = [4]uint8{v, v, v, v}
		}
	}
	for i := 0; i < 16; i += 4 {
		copy(w[i*workStride+17:], right[:])
	}
	for i, mode := range d.parts {
		at := (i>>2*4+1)*workStride + i&3*4 + 1
		part(w[at-workStride-1:], mode)
		d.residual.add(i, w[at:], workStride)
	}
	for i := range 16 {
		copy(plane[(y+i)*stride+x:][:16], w[(i+1)*workStride+1:])
	}
}

// part predicts 4x4 samples (12.3). w starts at the corner above and to the left of them.
func part(w []uint8, mode uint8) {
	const s = workStride
	w = w[:4*s+5]
	// The samples around the part, from the bottom left to the top right: e[4] is the corner.
	e := [13]int32{
		int32(w[4*s]), int32(w[3*s]), int32(w[2*s]), int32(w[s]), int32(w[0]), int32(w[1]), int32(w[2]),
		int32(w[3]), int32(w[4]), int32(w[5]), int32(w[6]), int32(w[7]), int32(w[8]),
	}
	two := func(i int) uint8 { return uint8((e[i] + e[i+1] + 1) >> 1) }
	three := func(i int) uint8 { return uint8((e[i-1] + 2*e[i] + e[i+1] + 2) >> 2) }
	set := func(v uint8, places ...int) {
		for _, p := range places {
			w[s+1+p>>4*s+p&15] = v
		}
	}
	switch mode {
	case partAverage:
		sum := int32(4)
		for i := range 4 {
			sum += e[i] + e[5+i]
		}
		for y := 1; y <= 4; y++ {
			for x := 1; x <= 4; x++ {
				w[y*s+x] = uint8(sum >> 3)
			}
		}
	case partGradient:
		for y := 1; y <= 4; y++ {
			for x := 1; x <= 4; x++ {
				w[y*s+x] = clip(e[4-y] + e[4+x] - e[4])
			}
		}
	case partVertical:
		for x := range 4 {
			set(three(5+x), x, 0x10+x, 0x20+x, 0x30+x)
		}
	case partHorizontal:
		for y := range 3 {
			v := three(3 - y)
			set(v, y<<4, y<<4+1, y<<4+2, y<<4+3)
		}
		set(uint8((e[1]+3*e[0]+2)>>2), 0x30, 0x31, 0x32, 0x33)
	case partDownLeft:
		set(three(6), 0x00)
		set(three(7), 0x01, 0x10)
		set(three(8), 0x02, 0x11, 0x20)
		set(three(9), 0x03, 0x12, 0x21, 0x30)
		set(three(10), 0x13, 0x22, 0x31)
		set(three(11), 0x23, 0x32)
		set(uint8((e[11]+3*e[12]+2)>>2), 0x33)
	case partDownRight:
		set(three(1), 0x30)
		set(three(2), 0x20, 0x31)
		set(three(3), 0x10, 0x21, 0x32)
		set(three(4), 0x00, 0x11, 0x22, 0x33)
		set(three(5), 0x01, 0x12, 0x23)
		set(three(6), 0x02, 0x13)
		set(three(7), 0x03)
	case partVerticalRight:
		set(three(2), 0x30)
		set(three(3), 0x20)
		set(three(4), 0x10, 0x31)
		set(two(4), 0x00, 0x21)
		set(three(5), 0x11, 0x32)
		set(two(5), 0x01, 0x22)
		set(three(6), 0x12, 0x33)
		set(two(6), 0x02, 0x23)
		set(three(7), 0x13)
		set(two(7), 0x03)
	case partVerticalLeft:
		set(two(5), 0x00)
		set(three(6), 0x10)
		set(two(6), 0x01, 0x20)
		set(three(7), 0x11, 0x30)
		set(two(7), 0x02, 0x21)
		set(three(8), 0x12, 0x31)
		set(two(8), 0x03, 0x22)
		set(three(9), 0x13, 0x32)
		// These two aren't halfway between their neighbours, unlike in later formats.
		set(three(10), 0x23)
		set(three(11), 0x33)
	case partHorizontalDown:
		set(two(0), 0x30)
		set(three(1), 0x31)
		set(two(1), 0x20, 0x32)
		set(three(2), 0x21, 0x33)
		set(two(2), 0x10, 0x22)
		set(three(3), 0x11, 0x23)
		set(two(3), 0x00, 0x12)
		set(three(4), 0x01, 0x13)
		set(three(5), 0x02)
		set(three(6), 0x03)
	case partHorizontalUp:
		set(two(2), 0x00)
		set(three(2), 0x01)
		set(two(1), 0x02, 0x10)
		set(three(1), 0x03, 0x11)
		set(two(0), 0x12, 0x20)
		set(uint8((e[1]+3*e[0]+2)>>2), 0x13, 0x21)
		set(uint8(e[0]), 0x22, 0x23, 0x30, 0x31, 0x32, 0x33)
	}
}

// inter makes a macroblock from another frame and its coefficients (18).
func (d *decoder) inter(m *macroblock, x, y int) {
	r := &d.residual
	from := d.refs[m.ref]
	plane, stride := d.now.planes[0], d.now.strides[0]
	at := 16 * (y*stride + x)
	luma := func(v motion, x, y, n int) {
		d.predict(plane, from.planes[0], stride, x, y, int(v.x>>2), int(v.y>>2), int(v.x&3)*2, int(v.y&3)*2, n)
	}
	chroma := func(v motion, x, y, n int) {
		if d.version == 3 {
			v.x, v.y = v.x&^7, v.y&^7
		}
		for i := 1; i < 3; i++ {
			d.predict(d.now.planes[i], from.planes[i], d.now.strides[i], x, y, int(v.x>>3), int(v.y>>3), int(v.x&7), int(v.y&7), n)
		}
	}
	if m.mode != split {
		r.spread()
		luma(m.motion, 16*x, 16*y, 16)
		chroma(m.motion, 8*x, 8*y, 8)
	} else {
		for i := 0; i < 4; i++ {
			k := i>>1*8 + i&1*2
			a, b, c, e := m.parts[k], m.parts[k+1], m.parts[k+4], m.parts[k+5]
			left, top := 16*x+i&1*8, 16*y+i>>1*8
			if a == b && a == c && a == e {
				luma(a, left, top, 8)
			} else {
				luma(a, left, top, 4)
				luma(b, left+4, top, 4)
				luma(c, left, top+4, 4)
				luma(e, left+4, top+4, 4)
			}
			// Chroma moves by the mean of the four, rounded away from zero.
			mean := func(sum int32) int32 {
				if sum < 0 {
					return (sum - 2) / 4
				}
				return (sum + 2) / 4
			}
			chroma(motion{mean(a.y + b.y + c.y + e.y), mean(a.x + b.x + c.x + e.x)}, left/2, top/2, 4)
		}
	}
	for i := range 16 {
		r.add(i, plane[at+i>>2*4*stride+i&3*4:], stride)
	}
	for i := range 2 {
		stride := d.now.strides[1+i]
		d.addChroma(i, d.now.planes[1+i][8*(y*stride+x):], stride)
	}
}

// sixTaps are the filters for positions between samples, by eighths.
var sixTaps = [8][6]int32{
	{0, 0, 128, 0, 0, 0}, {0, -6, 123, 12, -1, 0}, {2, -11, 108, 36, -8, 1}, {0, -9, 93, 50, -6, 0},
	{3, -16, 77, 77, -16, 3}, {0, -6, 50, 93, -9, 0}, {1, -8, 36, 108, -11, 2}, {0, -1, 12, 123, -6, 0},
}

// predict copies the square of n samples a side at x, y from another frame, moved by dx, dy
// and eighths of a sample.
func (d *decoder) predict(plane, from []uint8, stride, x, y, dx, dy, partX, partY, n int) {
	to := plane[y*stride+x:]
	x, y = x+dx, y+dy
	rows := len(from) / stride
	at := y*stride + x
	fromStride := stride
	if x < 2 || y < 2 || x+n+3 > stride || y+n+3 > rows {
		// Beyond its edges, a frame goes on as it is there.
		w := d.around[:]
		for i := range n + 5 {
			row := from[min(max(y-2+i, 0), rows-1)*stride:][:stride]
			out := w[i*21:][:n+5]
			if left := x - 2; left >= 0 && left+n+5 <= stride {
				copy(out, row[left:])
				continue
			}
			for k := range out {
				out[k] = row[min(max(x-2+k, 0), stride-1)]
			}
		}
		from, fromStride, at = w, 21, 2*21+2
	}
	if partX|partY == 0 {
		for i := range n {
			copy(to[i*stride:][:n], from[at+i*fromStride:][:n])
		}
		return
	}
	if d.version != 0 {
		d.blend(to, stride, from[at:], fromStride, int32(partX), int32(partY), n)
		return
	}
	if partX != 0 {
		// The rows that filtering downwards needs are two before and three after.
		out, outStride, first, count := to, stride, at, n
		if partY != 0 {
			out, outStride, first, count = d.between[:], 16, at-2*fromStride, n+5
		}
		f := &sixTaps[partX]
		for i := range count {
			in, row := from[first+i*fromStride-2:][:n+5], out[i*outStride:][:n]
			if partX&1 != 0 {
				// The outer taps of the odd positions are 0.
				for k := range row {
					in := in[k:][:5]
					row[k] = clip((int32(in[1])*f[1] + int32(in[2])*f[2] + int32(in[3])*f[3] + int32(in[4])*f[4] + 64) >> 7)
				}
				continue
			}
			for k := range row {
				in := in[k:][:6]
				row[k] = clip((int32(in[0])*f[0] + int32(in[1])*f[1] + int32(in[2])*f[2] + int32(in[3])*f[3] + int32(in[4])*f[4] + int32(in[5])*f[5] + 64) >> 7)
			}
		}
		from, fromStride, at = d.between[:], 16, 2*16
	}
	if partY != 0 {
		f := &sixTaps[partY]
		for i := range n {
			first := at + i*fromStride
			a, b, c := from[first-2*fromStride:][:n], from[first-fromStride:][:n], from[first:][:n]
			d, e, g := from[first+fromStride:][:n], from[first+2*fromStride:][:n], from[first+3*fromStride:][:n]
			row := to[i*stride:][:n]
			for k := range row {
				row[k] = clip((int32(a[k])*f[0] + int32(b[k])*f[1] + int32(c[k])*f[2] + int32(d[k])*f[3] + int32(e[k])*f[4] + int32(g[k])*f[5] + 64) >> 7)
			}
		}
	}
}

// blend is the simpler filter of versions 1 to 3: between two samples each way.
func (d *decoder) blend(to []uint8, stride int, from []uint8, fromStride int, partX, partY int32, n int) {
	for i := range n + 1 {
		in, row := from[i*fromStride:][:n+1], d.between[i*16:][:n]
		for k := range row {
			row[k] = uint8((int32(in[k])*(8-partX) + int32(in[k+1])*partX + 4) >> 3)
		}
	}
	for i := range n {
		a, b, row := d.between[i*16:][:n], d.between[(i+1)*16:][:n], to[i*stride:][:n]
		for k := range row {
			row[k] = uint8((int32(a[k])*(8-partY) + int32(b[k])*partY + 4) >> 3)
		}
	}
}
