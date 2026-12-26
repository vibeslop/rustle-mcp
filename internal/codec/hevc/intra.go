package hevc

const (
	planar = 0
	flat   = 1
)

// predictIntra fills a transform block from the samples around it (8.4.4.2). x and y are in
// the plane's samples.
func (c *coder) predictIntra(plane, x, y, log, mode int) {
	n := 1 << log
	samples, stride := c.p.planes[plane], c.p.strides[plane]
	at := y*stride + x
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.subX, c.subY
	}
	// left and up are the samples along the two sides, each from the corner out.
	var sides [2][2*32 + 1]uint16
	left, up := &sides[0], &sides[1]

	lx, ly := x<<subX, y<<subY
	corner := c.available(lx, ly, lx-1, ly-1)
	lefts, ups := 0, 0
	if c.available(lx, ly, lx-1, ly) {
		lefts = n
		if c.available(lx, ly, lx-1, ly+n<<subY) {
			lefts += min(n, c.height>>subY-y-n)
		}
	}
	if c.available(lx, ly, lx, ly-1) {
		ups = n
		if c.available(lx, ly, lx+n<<subX, ly-1) {
			ups += min(n, c.width>>subX-x-n)
		}
	}
	if c.s.constrainedIntra && c.s.kind != sliceI {
		c.gather(left, up, plane, x, y, n, lefts, ups, corner)
	} else {
		for i, k := 0, at-1; i < lefts; i++ {
			left[1+i] = samples[k]
			k += stride
		}
		if ups > 0 {
			copy(up[1:], samples[at-stride:][:ups])
		}
		if corner {
			left[0] = samples[at-stride-1]
		}
		c.extend(left, up, plane, n, lefts, ups, corner)
	}
	up[0] = left[0]

	if mode != flat && log > 2 && (plane == 0 || c.chroma == 3) {
		off := min(max(mode-26, 26-mode), max(mode-10, 10-mode))
		if mode == planar || off > [6]int{3: 7, 4: 1, 5: 0}[log] {
			c.smooth(left, up, plane, n)
		}
	}
	to := samples[at:]
	switch mode {
	case planar:
		right, below := int32(up[n+1]), int32(left[n+1])
		for j := range n {
			row, l := to[j*stride:][:n], int32(left[1+j])
			for i := range row {
				row[i] = uint16((int32(n-1-i)*l + int32(i+1)*right + int32(n-1-j)*int32(up[1+i]) + int32(j+1)*below + int32(n)) >> (log + 1))
			}
		}
	case flat:
		sum := n
		for i := 1; i <= n; i++ {
			sum += int(left[i]) + int(up[i])
		}
		v := uint16(sum >> (log + 1))
		for j := range n {
			row := to[j*stride:][:n]
			for i := range row {
				row[i] = v
			}
		}
		if plane == 0 && n < 32 {
			to[0] = (left[1] + 2*v + up[1] + 2) >> 2
			for i := 1; i < n; i++ {
				to[i] = (up[1+i] + 3*v + 2) >> 2
				to[i*stride] = (left[1+i] + 3*v + 2) >> 2
			}
		}
	default:
		c.angular(to, stride, left, up, plane, log, mode)
	}
}

// extend fills in the samples that are not there from those that are (8.4.4.2.2).
func (c *coder) extend(left, up *[65]uint16, plane, n, lefts, ups int, corner bool) {
	switch {
	case lefts == 0 && ups == 0 && !corner:
		v := uint16(1) << (c.depth[plane] - 1)
		for i := range 2*n + 1 {
			left[i], up[i] = v, v
		}
		return
	case lefts == 0:
		v := left[0]
		if !corner {
			v = up[1]
		}
		for i := range 2*n + 1 {
			left[i] = v
		}
	default:
		for i := lefts + 1; i <= 2*n; i++ {
			left[i] = left[lefts]
		}
		if !corner {
			left[0] = left[1]
		}
	}
	last := left[0]
	if ups > 0 {
		last = up[ups]
	}
	for i := ups + 1; i <= 2*n; i++ {
		up[i] = last
	}
}

// gather is for constrained prediction, which leaves out samples of inter blocks wherever
// they are along the sides.
func (c *coder) gather(left, up *[65]uint16, plane, x, y, n, lefts, ups int, corner bool) {
	samples, stride := c.p.planes[plane], c.p.strides[plane]
	at := y*stride + x
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = c.subX, c.subY
	}
	intra := func(x, y int) bool { return c.info[y<<subY>>2*c.across4+x<<subX>>2]&isIntra != 0 }
	// line is every sample from the bottom left, round the corner, to the top right.
	var line [4*32 + 1]uint16
	var have [4*32 + 1]bool
	for i := range lefts {
		if intra(x-1, y+i) {
			line[2*n-1-i], have[2*n-1-i] = samples[at-1+i*stride], true
		}
	}
	if corner && intra(x-1, y-1) {
		line[2*n], have[2*n] = samples[at-stride-1], true
	}
	for i := range ups {
		if intra(x+i, y-1) {
			line[2*n+1+i], have[2*n+1+i] = samples[at-stride+i], true
		}
	}
	first := 0
	for first < 4*n && !have[first] {
		first++
	}
	v := line[first]
	if !have[first] {
		v = 1 << (c.depth[plane] - 1)
	}
	for i := range 4*n + 1 {
		if have[i] {
			v = line[i]
		}
		if i <= 2*n {
			left[2*n-i] = v
		} else {
			up[i-2*n] = v
		}
	}
}

// smooth filters the samples around a block (8.4.4.2.3).
func (c *coder) smooth(left, up *[65]uint16, plane, n int) {
	corner, below, right := int32(left[0]), int32(left[2*n]), int32(up[2*n])
	if c.strongIntra && plane == 0 && n == 32 {
		limit := int32(1) << (c.depth[0] - 5)
		bent := func(end, middle int32) bool {
			d := corner + end - 2*middle
			return max(d, -d) >= limit
		}
		if !bent(right, int32(up[n])) && !bent(below, int32(left[n])) {
			for i := int32(1); i < 64; i++ {
				left[i] = uint16(((64-i)*corner + i*below + 32) >> 6)
				up[i] = uint16(((64-i)*corner + i*right + 32) >> 6)
			}
			return
		}
	}
	first := uint16((int32(left[1]) + 2*corner + int32(up[1]) + 2) >> 2)
	for _, side := range [2]*[65]uint16{left, up} {
		before := int32(corner)
		for i := 1; i < 2*n; i++ {
			v := int32(side[i])
			side[i] = uint16((before + 2*v + int32(side[i+1]) + 2) >> 2)
			before = v
		}
		side[0] = first
	}
}

// angular carries the sides into the block at one of 33 angles (8.4.4.2.6).
func (c *coder) angular(to []uint16, stride int, left, up *[65]uint16, plane, log, mode int) {
	n := 1 << log
	down := mode >= 18
	main, side := up, left
	if !down {
		main, side = left, up
	}
	angle := int(angles[mode])
	var line [32 + 66]uint16
	copy(line[32:], main[:2*n+1])
	if angle < 0 {
		inverse := int(inverses[mode])
		for i := -1; i >= n*angle>>5; i-- {
			line[32+i] = side[(i*inverse+128)>>8]
		}
	}
	if down {
		for j := range n {
			whole, part := (j+1)*angle>>5, uint32((j+1)*angle&31)
			row, from := to[j*stride:][:n], line[33+whole:][:n+1]
			if part == 0 {
				copy(row, from)
				continue
			}
			before := uint32(from[0])
			for i, v := range from[1:] {
				row[i] = uint16(((32-part)*before + part*uint32(v) + 16) >> 5)
				before = uint32(v)
			}
		}
	} else {
		for i := range n {
			whole, part := (i+1)*angle>>5, uint32((i+1)*angle&31)
			from := line[33+whole:][:n+1]
			before := uint32(from[0])
			k := i
			for _, v := range from[1:] {
				to[k] = uint16(((32-part)*before + part*uint32(v) + 16) >> 5)
				before = uint32(v)
				k += stride
			}
		}
	}
	if angle == 0 && plane == 0 && n < 32 {
		most := int32(1)<<c.depth[0] - 1
		step := stride
		if !down {
			step = 1
		}
		for j := range n {
			v := int32(main[1]) + (int32(side[1+j])-int32(main[0]))>>1
			to[j*step] = uint16(min(max(v, 0), most))
		}
	}
}
