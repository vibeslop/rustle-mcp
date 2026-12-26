package mpeg4

import (
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

// moves is where a macroblock is predicted from: the frame before (bit 0 of ways), the one
// after, or both.
type moves struct {
	ways          int
	fours, fields bool
	vectors       [2][4]vector
	from          [2][2]uint8 // which field each field is predicted from
}

// roundFour makes a chroma vector of the sum of four luma vectors.
func roundFour(sum int) int {
	return sum>>4<<1 + int([16]uint8{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2}[sum&15])
}

// halve takes a vector to chroma's half as many samples, keeping it off whole ones.
func halve(v int) int { return v>>1 | v&1 }

// shift predicts macroblock at.
func (d *decoder) shift(at int, m *moves) {
	x, y := at%d.layer.wide*16, at/d.layer.wide*16
	quarter := d.layer.quarter
	to := d.current.Planes
	mean := false
	down := d.pic.down
	luma := func(p, ref *mpeg.Plane, x, y, w, h int, v vector) {
		out := p.Data[y*p.Stride+x:]
		if quarter {
			interpolate(out, p.Stride, ref, 4*x+int(v.x), 4*y+int(v.y), w, h, down, mean)
		} else {
			mpeg.Predict(out, p.Stride, ref, 2*x+int(v.x), 2*y+int(v.y), w, h, down, mean)
		}
	}
	chroma := func(to, ref *[3]mpeg.Plane, y, h, vx, vy int) {
		for i := 1; i < 3; i++ {
			p := &to[i]
			mpeg.Predict(p.Data[y*p.Stride+x/2:], p.Stride, &ref[i], x+vx, 2*y+vy, 8, h, down, mean)
		}
	}
	for way := range 2 {
		if m.ways>>way&1 == 0 {
			continue
		}
		f := d.after
		if d.pic.kind == pictureB && way == 0 {
			f = d.before
		}
		ref := f.Planes
		v := &m.vectors[way]
		switch {
		case m.fields:
			for i := range 2 {
				var part, from [3]mpeg.Plane
				for k := range 3 {
					part[k], from[k] = to[k].Field(i), ref[k].Field(int(m.from[way][i]))
					// It is the whole frame's edges that go on outside, for both fields.
					from[k].Above, from[k].Below = ref[k].Row(0), ref[k].Row(ref[k].Height-1)
				}
				luma(&part[0], &from[0], x, y/2, 16, 8, v[i])
				vx, vy := int(v[i].x), int(v[i].y)
				if quarter {
					vx, vy = vx/2, vy>>1
				}
				chroma(&part, &from, y/4, 4, halve(vx), halve(vy))
			}
		case m.fours:
			sx, sy := 0, 0
			for i := range 4 {
				luma(&to[0], &ref[0], x+i&1*8, y+i>>1*8, 8, 8, v[i])
				vx, vy := int(v[i].x), int(v[i].y)
				if quarter {
					vx, vy = vx/2, vy/2
				}
				sx, sy = sx+vx, sy+vy
			}
			chroma(&to, &ref, y/2, 8, roundFour(sx), roundFour(sy))
		default:
			luma(&to[0], &ref[0], x, y, 16, 16, v[0])
			vx, vy := int(v[0].x), int(v[0].y)
			if quarter {
				vx, vy = vx/2, vy/2
			}
			chroma(&to, &ref, y/2, 8, halve(vx), halve(vy))
		}
		mean = true
	}
}

// interpolate predicts a block at quarter samples: across with an eight-tap filter for the
// halves, and the mean with the nearest whole sample for the quarters, then down in the same
// way. The filter sees only the block and one more row and column, mirrored at its edges
// (7.6.2.2).
func interpolate(to []byte, stride int, ref *mpeg.Plane, x, y, w, h int, down, mean bool) {
	fx, fy := x&3, y&3
	x, y = x>>2, y>>2
	var in [17 * 17]byte
	for r := range h + 1 {
		row := ref.Row(y + r)
		if x >= 0 && x+w+1 <= ref.Width {
			copy(in[r*17:][:w+1], row[x:])
			continue
		}
		for c := range w + 1 {
			in[r*17+c] = row[min(max(x+c, 0), ref.Width-1)]
		}
	}
	lower := int32(b2i(down))
	if fx != 0 {
		for r := range h + 1 {
			slide(in[r*17:], 1, w, fx, lower)
		}
	}
	if fy != 0 {
		for c := range w {
			slide(in[c:], 17, h, fy, lower)
		}
	}
	for r := range h {
		row, from := to[r*stride:][:w], in[r*17:][:w]
		if !mean {
			copy(row, from)
			continue
		}
		for c, v := range from {
			row[c] = byte((int(row[c]) + int(v) + 1) >> 1)
		}
	}
}

// slide moves n samples, step apart, by some quarters.
func slide(s []byte, step, n, quarters int, lower int32) {
	// The samples with three more at each end.
	var a [17 + 6]int32
	for i := 0; i <= n; i++ {
		a[3+i] = int32(s[i*step])
	}
	for i := range 3 {
		a[2-i], a[4+n+i] = a[3+i], a[3+n-i]
	}
	for i := range n {
		b := a[i : i+8 : i+8]
		v := int32(mpeg.Clamp((20*(b[3]+b[4]) - 6*(b[2]+b[5]) + 3*(b[1]+b[6]) - (b[0] + b[7]) + 16 - lower) >> 5))
		switch quarters {
		case 1:
			v = (v + b[3] + 1 - lower) >> 1
		case 3:
			v = (v + b[4] + 1 - lower) >> 1
		}
		s[i*step] = byte(v)
	}
}

// warp is a picture's global motion: where a sample comes from, and how that changes to the
// right and downwards, in parts of a sample's accuracy.
type warp struct {
	points int
	// start is the first luma sample's place, and the first chroma sample's, in 1/s samples
	// shifted by scale.
	start [2][2]int
	step  [2][2]int // of x and y, by column and row
	scale [2]int
}

// readWarp reads the trajectories of up to three corners, and works out the warp (7.8.4 and
// 7.8.5).
func (d *decoder) readWarp(w *warp) error {
	r, l := &d.r, d.layer
	var by [3][2]int
	for i := range l.points {
		for k := range 2 {
			size := 0
			switch v := r.U(2); v {
			case 0:
			case 1:
				size = 1 + int(r.U(1))
			case 2:
				size = 3 + int(r.U(1))
			default:
				for size = 5; size < 14 && r.Flag(); size++ {
				}
			}
			if size > 0 {
				v := int(r.U(size))
				if v>>(size-1) == 0 {
					v += 1 - 1<<size
				}
				by[i][k] = v
			}
			if r.U(1) == 0 {
				return errPicture
			}
		}
	}
	s := 2 << l.accuracy
	rho := 3 - l.accuracy // 16/s is a power of two
	W, H := l.width, l.height
	i0 := [2]int{s / 2 * by[0][0], s / 2 * by[0][1]}
	*w = warp{points: l.points}
	alpha, beta := bits.Len(uint(W-1)), bits.Len(uint(H-1))
	if alpha == 0 {
		alpha = 1
	}
	if beta == 0 {
		beta = 1
	}
	// near divides, to the nearest, halves away from zero.
	near := func(a, b int) int {
		if a < 0 {
			return -((-a + b/2) / b)
		}
		return (a + b/2) / b
	}
	switch l.points {
	case 0, 1:
		w.step = [2][2]int{{s, 0}, {0, s}}
		w.start[0] = i0
		for k := range 2 {
			w.start[1][k] = i0[k]>>1 | i0[k]&1
		}
		return nil
	}
	i1 := [2]int{s / 2 * (2*W + by[1][0] + by[0][0]), s / 2 * (by[1][1] + by[0][1])}
	wide := 1 << alpha
	rr := 1 << rho
	v1 := [2]int{16*wide + near((W-wide)*rr*i0[0]+wide*(rr*i1[0]-16*W), W), near((W-wide)*rr*i0[1]+wide*rr*i1[1], W)}
	shift := alpha + rho
	a, b := v1[0]-rr*i0[0], v1[1]-rr*i0[1]
	if l.points == 2 {
		w.step = [2][2]int{{a, -b}, {b, a}}
	} else {
		i2 := [2]int{s / 2 * (by[2][0] + by[0][0]), s / 2 * (2*H + by[2][1] + by[0][1])}
		high := 1 << beta
		v2 := [2]int{near((H-high)*rr*i0[0]+high*rr*i2[0], H), 16*high + near((H-high)*rr*i0[1]+high*(rr*i2[1]-16*H), H)}
		c, e := v2[0]-rr*i0[0], v2[1]-rr*i0[1]
		least := min(alpha, beta)
		shift = alpha + beta + rho - least
		w.step = [2][2]int{{a << (beta - least), c << (alpha - least)}, {b << (beta - least), e << (alpha - least)}}
	}
	w.scale = [2]int{shift, shift + 2}
	for k := range 2 {
		w.start[0][k] = i0[k]<<shift + 1<<(shift-1)
		// A chroma sample at c is luma's 4c+1 in quarter steps.
		w.start[1][k] = w.step[k][0] + w.step[k][1] + i0[k]<<(shift+1) - 16<<(shift-rho) + 1<<(shift+1)
	}
	return nil
}

// average is a warped macroblock's motion as one vector, for the neighbours to expect.
func (d *decoder) average(at int) vector {
	w, l := &d.pic.warp, d.layer
	x, y := at%l.wide*16, at/l.wide*16
	fine := l.accuracy
	if l.quarter {
		fine--
	}
	var out [2]int
	for k := range 2 {
		sum := 0
		if w.points < 2 {
			sum = near2(w.start[0][k], fine)
		} else {
			own := (2 << l.accuracy) << w.scale[0]
			dx, dy := w.step[k][0], w.step[k][1]
			if k == 0 {
				dx -= own
			} else {
				dy -= own
			}
			v := w.start[0][k] + dx*x + dy*y
			for r := range 16 {
				for c := range 16 {
					sum += (v + dy*r + dx*c) >> w.scale[0]
				}
			}
			sum = near2(sum, 8+fine)
		}
		most := 1 << (d.pic.reach[0] + 4)
		out[k] = min(max(sum, -most), most-1)
	}
	return vector{int16(out[0]), int16(out[1])}
}

// near2 divides by a power of two, to the nearest, halves away from zero.
func near2(v, by int) int {
	if by < 0 {
		return v << -by
	}
	half := 1 << by >> 1
	if v > 0 {
		return (v + half) >> by
	}
	return (v + half - 1) >> by
}

// warp predicts macroblock at from the frame before, moved as a whole.
func (d *decoder) warp(at int) {
	w, l := &d.pic.warp, d.layer
	mbx, mby := at%l.wide, at/l.wide
	fine := l.accuracy + 1 // s is two to this
	s := 1 << fine
	round := s*s/2 - b2i(d.pic.down)
	for i := range 3 {
		size, set := 16, 0
		if i > 0 {
			size, set = 8, 1
		}
		to, from := &d.current.Planes[i], &d.after.Planes[i]
		mul := 1
		if set == 1 && w.points >= 2 {
			mul = 4 // Chroma's steps are in quarters.
		}
		sample := func(x, y int) int {
			return int(from.Data[min(max(y, 0), from.Height-1)*from.Stride+min(max(x, 0), from.Width-1)])
		}
		for r := range size {
			y := mby*size + r
			row := to.Data[y*to.Stride+mbx*size:][:size]
			for c := range row {
				x := mbx*size + c
				u := (w.start[set][0] + mul*(w.step[0][0]*x+w.step[0][1]*y)) >> w.scale[set]
				v := (w.start[set][1] + mul*(w.step[1][0]*x+w.step[1][1]*y)) >> w.scale[set]
				px, py, fx, fy := u>>fine, v>>fine, u&(s-1), v&(s-1)
				a, b, e, f := sample(px, py), sample(px+1, py), sample(px, py+1), sample(px+1, py+1)
				row[c] = byte(((s-fy)*((s-fx)*a+fx*b) + fy*((s-fx)*e+fx*f) + round) >> (2 * fine))
			}
		}
	}
}
