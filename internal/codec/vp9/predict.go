package vp9

// surround predicts a transform's square from the samples above it and to its left (8.5.1).
func (c *coder) surround(plane, x, y int, transform, mode uint8, haveLeft, haveAbove, more bool) {
	size := 4 << transform
	stride := c.p.strides[plane]
	samples := c.p.planes[plane]
	endX, endY := c.columns*8, c.rows*8
	if plane > 0 {
		endX, endY = endX>>c.h.subX, endY>>c.h.subY
	}
	middle := uint16(1) << (c.h.depth - 1)
	at := y*stride + x
	to := samples[at:]

	// edge is the row above, from the sample left of it; 32 more follow for the slanted modes.
	edge, side := c.edge[:1+2*size], c.side[:size]
	above := edge[1:]
	if haveAbove {
		n := min(size, endX-x)
		copy(above, samples[at-stride:][:n])
		for i := n; i < size; i++ {
			above[i] = above[n-1]
		}
		edge[0] = middle + 1
		if haveLeft {
			edge[0] = samples[at-stride-1]
		}
	} else {
		for i := range edge {
			edge[i] = middle - 1
		}
	}
	if mode == mode45 || mode == mode63 {
		// Only the smallest squares look further right.
		if haveAbove && more && transform == 0 && x+8 <= endX {
			copy(above[size:], samples[at-stride+size:][:size])
		} else {
			for i := size; i < 2*size; i++ {
				above[i] = above[size-1]
			}
		}
	}
	above = above[:2*size]
	if haveLeft {
		n := min(size, endY-y)
		for i := range side {
			side[i] = samples[at+min(i, n-1)*stride-1]
		}
	} else {
		for i := range side {
			side[i] = middle + 1
		}
	}

	mean2 := func(a, b uint16) uint16 { return uint16((uint32(a) + uint32(b) + 1) >> 1) }
	mean3 := func(a, b, c uint16) uint16 { return uint16((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }
	switch mode {
	case modeV:
		for i := range size {
			copy(to[i*stride:][:size], above)
		}
	case modeH:
		for i, v := range side {
			row := to[i*stride:][:size]
			for j := range row {
				row[j] = v
			}
		}
	case modeTM:
		corner, most := int32(edge[0]), int32(1)<<c.h.depth-1
		for i, v := range side {
			row, a := to[i*stride:][:size], above[:size]
			more := int32(v) - corner
			for j := range row {
				row[j] = uint16(min(max(int32(a[j])+more, 0), most))
			}
		}
	case mode45:
		// Each row is the one before it, a sample further.
		line := c.predicted[0][:2*size]
		for i := range 2*size - 2 {
			line[i] = mean3(above[i], above[i+1], above[i+2])
		}
		line[2*size-2] = above[2*size-1]
		for i := range size {
			copy(to[i*stride:][:size], line[i:])
		}
	case mode63:
		var lines [2][64]uint16
		for i := range size + size/2 {
			lines[0][i] = mean2(above[i], above[i+1])
			lines[1][i] = mean3(above[i], above[i+1], above[min(i+2, 2*size-1)])
		}
		for i := range size {
			copy(to[i*stride:][:size], lines[i&1][i/2:])
		}
	case mode207:
		// Each row is the one before it, two samples further.
		line := c.predicted[0][:3*size]
		end := side[size-1]
		for i := range line {
			line[i] = end
		}
		for i := range size - 1 {
			line[2*i] = mean2(side[i], side[i+1])
			line[2*i+1] = mean3(side[i], side[i+1], side[min(i+2, size-1)])
		}
		for i := range size {
			copy(to[i*stride:][:size], line[2*i:])
		}
	case mode135:
		// The left column upwards, the corner and the row above make one line.
		line := c.predicted[0][:2*size+1]
		for i, v := range side {
			line[size-1-i] = v
		}
		copy(line[size:], edge[:size+1])
		smooth := c.predicted[1][:2*size-1]
		for i := range smooth {
			smooth[i] = mean3(line[i], line[i+1], line[i+2])
		}
		for i := range size {
			copy(to[i*stride:][:size], smooth[size-1-i:])
		}
	case mode117:
		row0, row1 := to[:size], to[stride:][:size]
		row1[0] = mean3(side[0], edge[0], edge[1])
		for j := range size {
			row0[j] = mean2(edge[j], edge[j+1])
			if j > 0 {
				row1[j] = mean3(edge[j-1], edge[j], edge[j+1])
			}
		}
		for i := 2; i < size; i++ {
			row := to[i*stride:][:size]
			if i == 2 {
				row[0] = mean3(edge[0], side[0], side[1])
			} else {
				row[0] = mean3(side[i-3], side[i-2], side[i-1])
			}
			copy(row[1:], to[(i-2)*stride:][:size-1])
		}
	case mode153:
		row0 := to[:size]
		row0[0], row0[1] = mean2(side[0], edge[0]), mean3(side[0], edge[0], edge[1])
		for j := 2; j < size; j++ {
			row0[j] = mean3(edge[j-2], edge[j-1], edge[j])
		}
		for i := 1; i < size; i++ {
			row := to[i*stride:][:size]
			row[0] = mean2(side[i-1], side[i])
			if i == 1 {
				row[1] = mean3(edge[0], side[0], side[1])
			} else {
				row[1] = mean3(side[i-2], side[i-1], side[i])
			}
			copy(row[2:], to[(i-1)*stride:][:size-2])
		}
	default:
		sum, n := uint32(0), 0
		if haveLeft {
			for _, v := range side {
				sum += uint32(v)
			}
			n += size
		}
		if haveAbove {
			for _, v := range above[:size] {
				sum += uint32(v)
			}
			n += size
		}
		mean := middle
		if n > 0 {
			mean = uint16((sum + uint32(n)/2) / uint32(n))
		}
		for i := range size {
			row := to[i*stride:][:size]
			for j := range row {
				row[j] = mean
			}
		}
	}
}

// compensate predicts one plane of a block from other frames (8.5.2). w and h count fours of
// samples, of which only endX and endY are in the frame.
func (c *coder) compensate(b *block, plane, x, y, w, h, endX, endY int) {
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.h.subX, c.h.subY
	}
	if b.size >= square8 {
		c.move(b, plane, x, y, min(w, endX)*4, min(h, endY)*4, subX, subY, func(m *[4]vector) vector { return m[0] })
		return
	}
	for j := range h {
		for i := range w {
			c.move(b, plane, x+4*i, y+4*j, 4, 4, subX, subY, func(m *[4]vector) vector {
				part := j*w + i
				// Chroma moves by the mean of the parts it covers.
				switch {
				case subX+subY == 0:
					return m[part]
				case subX == 0:
					return mean(m[part], m[part+2], vector{}, vector{}, 2)
				case subY == 0:
					return mean(m[part], m[part+1], vector{}, vector{}, 2)
				}
				return mean(m[0], m[1], m[2], m[3], 4)
			})
		}
	}
}

func mean(a, b, c, d vector, n int) vector {
	round := func(v int) int16 {
		if v < 0 {
			return int16((v - n/2) / n)
		}
		return int16((v + n/2) / n)
	}
	return vector{round(int(a.y) + int(b.y) + int(c.y) + int(d.y)), round(int(a.x) + int(b.x) + int(c.x) + int(d.x))}
}

// move predicts a rectangle from the frames a block refers to.
func (c *coder) move(b *block, plane, x, y, w, h, subX, subY int, motion func(*[4]vector) vector) {
	stride := c.p.strides[plane]
	to := c.p.planes[plane][y*stride+x:]
	bw, bh := wide8[b.size], high8[b.size]
	pair := b.ref[1] > inside
	for i := range 1 + boolToInt(pair) {
		v := motion(&b.motion[i])
		// Vectors are clamped a little outside the frame, in sixteenths of a sample.
		spareX, spareY := (4+bw*8>>subX)<<4, (4+bh*8>>subY)<<4
		my := min(max(2*int(v.y)>>subY, (-c.row*128)>>subY-spareY), (c.rows-bh-c.row)*128>>subY+spareY-16)
		mx := min(max(2*int(v.x)>>subX, (-c.column*128)>>subX-spareX), (c.columns-bw-c.column)*128>>subX+spareX-16)
		into, across := to, stride
		if pair {
			into, across = c.predicted[i][:], 64
		}
		from := c.refs[b.ref[i]]
		if from.width == c.h.width && from.height == c.h.height {
			source, step := c.window(from, plane, x+mx>>4-3, y+my>>4-3, w+7, h+7)
			c.interpolate(into, across, source, step, w, h, &taps[b.filter], mx&15, my&15)
		} else {
			c.scaled(into, across, from, plane, x, y, w, h, subX, subY, mx, my, &taps[b.filter])
		}
	}
	if pair {
		for j := range h {
			row, a, b := to[j*stride:][:w], c.predicted[0][j*64:][:w], c.predicted[1][j*64:][:w]
			for i := range row {
				row[i] = uint16((uint32(a[i]) + uint32(b[i]) + 1) >> 1)
			}
		}
	}
}

// window is a rectangle of a frame's samples, with the outermost repeated past its sides.
func (c *coder) window(from *picture, plane, x, y, w, h int) ([]uint16, int) {
	samples, stride := from.planes[plane], from.strides[plane]
	wide, high := from.width, from.height
	if plane > 0 {
		wide, high = (wide+c.h.subX)>>c.h.subX, (high+c.h.subY)>>c.h.subY
	}
	if x >= 0 && y >= 0 && x+w <= wide && y+h <= high {
		return samples[y*stride+x:], stride
	}
	for j := range h {
		row := samples[min(max(y+j, 0), high-1)*stride:][:wide]
		to := c.border[j*w:][:w]
		i := 0
		for ; i < w && x+i < 0; i++ {
			to[i] = row[0]
		}
		if at := x + i; at < wide && i < w {
			i += copy(to[i:], row[at:])
		}
		for ; i < w; i++ {
			to[i] = row[wide-1]
		}
	}
	return c.border[:], w
}

// interpolate finds samples between others, sixteenths apart (8.5.2.4). from starts three
// rows above the block and three samples before it.
func (c *coder) interpolate(to []uint16, across int, from []uint16, stride, w, h int, taps *[16][8]int32, fx, fy int) {
	most := int32(1)<<c.h.depth - 1
	switch {
	case fx|fy == 0:
		for j := range h {
			copy(to[j*across:][:w], from[(j+3)*stride+3:][:w])
		}
	case fy == 0:
		sideways(to, across, from[3*stride:], stride, w, h, &taps[fx], most)
	case fx == 0:
		downwards(to, across, from[3:], stride, w, h, &taps[fy], most)
	default:
		sideways(c.halves[:], 64, from, stride, w, h+7, &taps[fx], most)
		downwards(to, across, c.halves[:], 64, w, h, &taps[fy], most)
	}
}

func sideways(to []uint16, across int, from []uint16, stride, w, h int, t *[8]int32, most int32) {
	for j := range h {
		row, f := to[j*across:][:w], from[j*stride:][:w+7]
		for i := range row {
			s := f[i:][:8:8]
			v := (t[0]*int32(s[0]) + t[1]*int32(s[1]) + t[2]*int32(s[2]) + t[3]*int32(s[3]) +
				t[4]*int32(s[4]) + t[5]*int32(s[5]) + t[6]*int32(s[6]) + t[7]*int32(s[7]) + 64) >> 7
			row[i] = uint16(min(max(v, 0), most))
		}
	}
}

func downwards(to []uint16, across int, from []uint16, stride, w, h int, t *[8]int32, most int32) {
	for j := range h {
		row := to[j*across:][:w]
		f := from[j*stride:]
		a, b, c, d := f[:w], f[stride:][:w], f[2*stride:][:w], f[3*stride:][:w]
		e, g, k, l := f[4*stride:][:w], f[5*stride:][:w], f[6*stride:][:w], f[7*stride:][:w]
		for i := range row {
			v := (t[0]*int32(a[i]) + t[1]*int32(b[i]) + t[2]*int32(c[i]) + t[3]*int32(d[i]) +
				t[4]*int32(e[i]) + t[5]*int32(g[i]) + t[6]*int32(k[i]) + t[7]*int32(l[i]) + 64) >> 7
			row[i] = uint16(min(max(v, 0), most))
		}
	}
}

// scaled predicts from a frame of another size (8.5.2.3), as a video call's are when its
// picture grows or shrinks between keyframes.
func (c *coder) scaled(to []uint16, across int, from *picture, plane, x, y, w, h, subX, subY, mx, my int, taps *[16][8]int32) {
	const precision = 14
	scaleX, scaleY := from.width<<precision/c.h.width, from.height<<precision/c.h.height
	stepX, stepY := 16*scaleX>>precision, 16*scaleY>>precision
	// The fraction is the luma position's even for chroma.
	startX := (x*scaleX>>precision)<<4 + mx*scaleX>>precision + 16*(x<<subX)*scaleX>>precision&15
	startY := (y*scaleY>>precision)<<4 + my*scaleY>>precision + 16*(y<<subY)*scaleY>>precision&15
	most := int32(1)<<c.h.depth - 1
	wide := ((w-1)*stepX+startX&15)>>4 + 8
	high := ((h-1)*stepY+startY&15)>>4 + 8
	source, stride := c.window(from, plane, startX>>4-3, startY>>4-3, wide, high)
	for j := range high {
		row, f := c.halves[j*64:][:w], source[j*stride:][:wide]
		at := startX & 15
		for i := range row {
			t, s := &taps[at&15], f[at>>4:][:8:8]
			sum := int32(64)
			for k, v := range t {
				sum += v * int32(s[k])
			}
			row[i] = uint16(min(max(sum>>7, 0), most))
			at += stepX
		}
	}
	at := startY & 15
	for j := range h {
		downwards(to[j*across:], across, c.halves[at>>4*64:], 64, w, 1, &taps[at&15], most)
		at += stepY
	}
}
