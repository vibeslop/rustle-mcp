package hevc

// Predictions are made at 14 bits, and brought back to the picture's depth when the one or
// two of them are put together (8.5.3.3).
const wideDepth = 14

// compensate predicts a rectangle from the pictures its motion points at.
func (c *coder) compensate(x, y, w, h int, m *motion) {
	s := c.s
	planes := 3
	if c.chroma == 0 {
		planes = 1
	}
	single := m.ref[0] < 0 || m.ref[1] < 0
	for plane := range planes {
		subX, subY := 0, 0
		if plane > 0 {
			subX, subY = c.subX, c.subY
		}
		w, h, px, py := w>>subX, h>>subY, x>>subX, y>>subY
		stride := c.p.strides[plane]
		to := c.p.planes[plane][py*stride+px:]
		n := 0
		for l := range 2 {
			if m.ref[l] < 0 {
				continue
			}
			from := s.refs[l][m.ref[l]]
			vx, vy := int(m.by[l].x), int(m.by[l].y)
			var fx, fy, margin int
			if plane == 0 {
				fx, fy, margin = vx&3, vy&3, 3
				vx, vy = vx>>2, vy>>2
			} else {
				// Eighths of a chroma sample, whichever way chroma is sampled.
				fx, fy, margin = vx&(4<<subX-1)<<(1-subX), vy&(4<<subY-1)<<(1-subY), 1
				vx, vy = vx>>(2+subX), vy>>(2+subY)
			}
			source, across := c.window(from, plane, px+vx, py+vy, w, h, margin)
			if fx|fy == 0 && !s.weighted && single {
				at := margin*across + margin
				for j := range h {
					copy(to[j*stride:][:w], source[at+j*across:][:w])
				}
				n = -1
				break
			}
			if plane == 0 {
				c.luma(&c.predicted[n], source, across, w, h, fx, fy)
			} else {
				c.color(&c.predicted[n], source, across, w, h, fx, fy, plane)
			}
			n++
		}
		depth := c.depth[plane]
		most := int32(1)<<depth - 1
		switch {
		case n < 0:
		case s.weighted:
			c.weigh(to, stride, w, h, plane, m, n)
		case n == 1:
			down := wideDepth - depth
			round := int32(1) << (down - 1)
			for j := range h {
				row, a := to[j*stride:][:w], c.predicted[0][j*64:][:w]
				for i, v := range a {
					row[i] = uint16(min(max((int32(v)+round)>>down, 0), most))
				}
			}
		default:
			down := wideDepth + 1 - depth
			round := int32(1) << (down - 1)
			for j := range h {
				row, a, b := to[j*stride:][:w], c.predicted[0][j*64:][:w], c.predicted[1][j*64:][:w]
				for i, v := range a {
					row[i] = uint16(min(max((int32(v)+int32(b[i])+round)>>down, 0), most))
				}
			}
		}
	}
}

// weigh is explicit weighted prediction (8.5.3.3.4.3).
func (c *coder) weigh(to []uint16, stride, w, h, plane int, m *motion, n int) {
	t := &c.s.weight
	most := int32(1)<<c.depth[plane] - 1
	down := t.shift[plane] + wideDepth - c.depth[plane]
	if n == 1 {
		l := one(m.ref[0] < 0)
		by, plus := t.by[l][m.ref[l]][plane], t.to[l][m.ref[l]][plane]
		round := int32(1) << (down - 1)
		for j := range h {
			row, a := to[j*stride:][:w], c.predicted[0][j*64:][:w]
			for i, v := range a {
				row[i] = uint16(min(max((int32(v)*by+round)>>down+plus, 0), most))
			}
		}
		return
	}
	by0, by1 := t.by[0][m.ref[0]][plane], t.by[1][m.ref[1]][plane]
	round := (t.to[0][m.ref[0]][plane] + t.to[1][m.ref[1]][plane] + 1) << down
	for j := range h {
		row, a, b := to[j*stride:][:w], c.predicted[0][j*64:][:w], c.predicted[1][j*64:][:w]
		for i, v := range a {
			row[i] = uint16(min(max((int32(v)*by0+int32(b[i])*by1+round)>>(down+1), 0), most))
		}
	}
}

// window is the samples of a rectangle of a picture and of those the filters need around it:
// margin before, and margin+1 after. Past the picture's sides its outermost samples repeat.
func (c *coder) window(from *picture, plane, x, y, w, h, margin int) ([]uint16, int) {
	samples, stride := from.planes[plane], from.strides[plane]
	wide, high := c.width, c.height
	if plane > 0 {
		wide, high = wide>>c.subX, high>>c.subY
	}
	x, y, w, h = x-margin, y-margin, w+2*margin+1, h+2*margin+1
	rows := min(max(y+h, 1), high)
	if plane > 0 {
		rows <<= c.subY
	}
	from.Await(rows)
	if x >= 0 && y >= 0 && x+w <= wide && y+h <= high {
		return samples[y*stride+x:], stride
	}
	const across = 80
	for j := range h {
		row := samples[min(max(y+j, 0), high-1)*stride:][:wide]
		to := c.border[j*across:][:w]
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
	return c.border[:], across
}

// luma interpolates between samples a quarter apart (8.5.3.3.3.1). from starts three rows
// above the block and three samples before it.
func (c *coder) luma(to *[64 * 64]int16, from []uint16, stride, w, h, fx, fy int) {
	down := c.depth[0] - 8
	at := 3*stride + 3
	switch {
	case fx|fy == 0:
		up := wideDepth - c.depth[0]
		for j := range h {
			row := to[j*64:][:w]
			for i, v := range from[at+j*stride:][:w] {
				row[i] = int16(v << up)
			}
		}
	case fy == 0:
		across8(to[:], 64, from[3*stride:], stride, w, h, &lumaTaps[fx], down)
	case fx == 0:
		down8(to[:], from[3:], stride, w, h, &lumaTaps[fy], down)
	default:
		across8(c.halves[:], 64, from, stride, w, h+7, &lumaTaps[fx], down)
		down8(to[:], c.halves[:], 64, w, h, &lumaTaps[fy], 6)
	}
}

// color interpolates chroma between samples an eighth apart (8.5.3.3.3.2).
func (c *coder) color(to *[64 * 64]int16, from []uint16, stride, w, h, fx, fy, plane int) {
	down := c.depth[plane] - 8
	at := stride + 1
	switch {
	case fx|fy == 0:
		up := wideDepth - c.depth[plane]
		for j := range h {
			row := to[j*64:][:w]
			for i, v := range from[at+j*stride:][:w] {
				row[i] = int16(v << up)
			}
		}
	case fy == 0:
		across4(to[:], 64, from[stride:], stride, w, h, &chromaTaps[fx], down)
	case fx == 0:
		down4(to[:], from[1:], stride, w, h, &chromaTaps[fy], down)
	default:
		across4(c.halves[:], 64, from, stride, w, h+3, &chromaTaps[fx], down)
		down4(to[:], c.halves[:], 64, w, h, &chromaTaps[fy], 6)
	}
}

func across8(to []int16, toStride int, from []uint16, stride, w, h int, t *[8]int32, down int) {
	for j := range h {
		row, f := to[j*toStride:][:w], from[j*stride:][:w+7]
		for i := range row {
			s := f[i:][:8:8]
			row[i] = int16((t[0]*int32(s[0]) + t[1]*int32(s[1]) + t[2]*int32(s[2]) + t[3]*int32(s[3]) +
				t[4]*int32(s[4]) + t[5]*int32(s[5]) + t[6]*int32(s[6]) + t[7]*int32(s[7])) >> down)
		}
	}
}

func across4(to []int16, toStride int, from []uint16, stride, w, h int, t *[4]int32, down int) {
	for j := range h {
		row, f := to[j*toStride:][:w], from[j*stride:][:w+3]
		for i := range row {
			s := f[i:][:4:4]
			row[i] = int16((t[0]*int32(s[0]) + t[1]*int32(s[1]) + t[2]*int32(s[2]) + t[3]*int32(s[3])) >> down)
		}
	}
}

func down8[T uint16 | int16](to []int16, from []T, stride, w, h int, t *[8]int32, down int) {
	for j := range h {
		row := to[j*64:][:w]
		f := from[j*stride:]
		a, b, c, d := f[:w], f[stride:][:w], f[2*stride:][:w], f[3*stride:][:w]
		e, g, k, l := f[4*stride:][:w], f[5*stride:][:w], f[6*stride:][:w], f[7*stride:][:w]
		for i := range row {
			row[i] = int16((t[0]*int32(a[i]) + t[1]*int32(b[i]) + t[2]*int32(c[i]) + t[3]*int32(d[i]) +
				t[4]*int32(e[i]) + t[5]*int32(g[i]) + t[6]*int32(k[i]) + t[7]*int32(l[i])) >> down)
		}
	}
}

func down4[T uint16 | int16](to []int16, from []T, stride, w, h int, t *[4]int32, down int) {
	for j := range h {
		row := to[j*64:][:w]
		f := from[j*stride:]
		a, b, c, d := f[:w], f[stride:][:w], f[2*stride:][:w], f[3*stride:][:w]
		for i := range row {
			row[i] = int16((t[0]*int32(a[i]) + t[1]*int32(b[i]) + t[2]*int32(c[i]) + t[3]*int32(d[i])) >> down)
		}
	}
}
