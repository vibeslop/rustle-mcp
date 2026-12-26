package av1

import "sync"

// Loop restoration (5.11.57, 5.11.58 and 7.17): filters whose weights are in the stream, for
// each unit of a frame.

// unit is how one square of a plane is restored.
type unit struct {
	kind   uint8
	set    uint8
	wiener [2][3]int8 // for columns, then for rows
	guided [2]int8
}

// restoration reads the units that begin in a superblock.
func (t *tile) restoration(r, c, step int) {
	h := t.h
	for p := range t.seq.count {
		if h.restore[p] == restoreNone {
			continue
		}
		subX, subY := t.sub(p)
		size := h.restoreSize[p]
		up := func(n, by int) int { return (n + by - 1) / by }
		times, by := 4>>subX, size
		if h.upscaled != h.width {
			times, by = times*h.denominator, by*8
		}
		for y := up(r*4>>subY, size); y < min(t.unitRows[p], up((r+step)*4>>subY, size)); y++ {
			for x := up(c*times, by); x < min(t.unitCols[p], up((c+step)*times, by)); x++ {
				t.readUnit(p, &t.units[p][y*t.unitCols[p]+x])
			}
		}
	}
}

func (t *tile) readUnit(plane int, u *unit) {
	switch t.h.restore[plane] {
	case restoreWiener:
		u.kind = uint8(toInt(t.flag(useWienerCdf)) * restoreWiener)
	case restoreSgrproj:
		u.kind = uint8(toInt(t.flag(useSgrprojCdf)) * restoreSgrproj)
	default:
		u.kind = uint8(t.symbol(restorationTypeCdf, 3))
	}
	near := func(low, high, k int, ref *int8) int8 {
		v := low + subexpRef(high+1-low, int(*ref)-low, func(n int) int { return t.subexp(n, k) })
		*ref = int8(v)
		return *ref
	}
	switch u.kind {
	case restoreWiener:
		for pass := range 2 {
			for i := toInt(plane > 0); i < 3; i++ {
				u.wiener[pass][i] = near(int(wienerTapsMin[i]), int(wienerTapsMax[i]), int(wienerTapsK[i]), &t.wienerRef[plane][pass][i])
			}
		}
	case restoreSgrproj:
		u.set = uint8(t.literal(4))
		for i := range 2 {
			low, high := int(sgrprojXqdMin[i]), int(sgrprojXqdMax[i])
			ref := &t.sgrRef[plane][i]
			if sgrParams[u.set][i*2] > 0 {
				near(low, high, 4, ref)
			} else if *ref = 0; i == 1 {
				*ref = int8(max(low, min(128-int(t.sgrRef[plane][0]), high)))
			}
			u.guided[i] = *ref
		}
	}
}

const (
	stripeHigh = 64
	unitWide   = 384 // a unit and a half, as the last of a row may be
	boxStride  = unitWide + 8
)

// boxes is what restoring a unit's part of a stripe needs.
type boxes struct {
	source  [(stripeHigh + 6) * boxStride]uint16 // with three samples more on every side
	between [(stripeHigh + 6) * boxStride]int16
	sums    [2][boxStride]int32 // of a column: samples and their squares
	a, b    [(stripeHigh + 2) * boxStride]int32
	flat    [2][stripeHigh * boxStride]int32
	before  [stripeHigh + 6][3]uint16 // the last columns of the unit on the left, unrestored
}

var boxesPool = sync.Pool{New: func() any { return new(boxes) }}

// keepStripes saves the two rows on either side of the line between two stripes, as they are
// before the deringing filter and at their full width.
func (d *job) keepStripes() {
	h, f := d.h, d.cur
	for p := range d.seq.count {
		if h.restore[p] == restoreNone {
			continue
		}
		subX, subY := d.seq.sub(p)
		width, height := (h.upscaled+subX)>>subX, (h.height+subY)>>subY
		lines := (h.height + 7) >> 6
		d.stripes[p] = sized(d.stripes[p], lines*4*width)
		for i := range lines * 4 {
			y := min(((i>>2+1)*64-8)>>subY-2+i&3, height-1)
			in, out := f.planes[p][y*f.strides[p]:], d.stripes[p][i*width:][:width]
			if h.upscaled != h.width {
				d.upscale(p, out, in)
			} else {
				copy(out, in)
			}
		}
	}
}

// restore filters a stripe of 64 rows, which begin 8 rows higher than superblocks do.
func (d *job) restore(s *boxes, stripe int) {
	h, f := d.h, d.cur
	for p := range d.seq.count {
		subX, subY := d.seq.sub(p)
		width, height := (h.upscaled+subX)>>subX, (h.height+subY)>>subY
		start := (stripe*64 - 8) >> subY
		end := min(start+64>>subY, height)
		top := max(start, 0)
		if h.restore[p] == restoreNone || top >= end {
			continue
		}
		stride := f.strides[p]
		size := h.restoreSize[p]
		row := min((top+8>>subY)/size, d.unitRows[p]-1)
		high := end - top
		line := func(y int) []uint16 {
			at := max(0, min(top+y, height-1))
			if at < start {
				return d.stripes[p][((stripe-1)*4+max(at-start+2, 0))*width:][:width]
			} else if past := at - (start + 64>>subY); past >= 0 {
				return d.stripes[p][(stripe*4+2+min(past, 1))*width:][:width]
			}
			return f.planes[p][at*stride:][:width]
		}
		for col := range d.unitCols[p] {
			from, until := col*size, (col+1)*size
			if col == d.unitCols[p]-1 {
				until = width
			}
			u := &d.units[p][row*d.unitCols[p]+col]
			out := f.planes[p][top*stride+from:]
			w := until - from
			// The unit on the left is already restored, but this one starts from how it was.
			var before [stripeHigh + 6][3]uint16
			before, s.before = s.before, before
			if col < d.unitCols[p]-1 {
				for y := range high {
					copy(s.before[y+3][:], out[y*stride+w-3:][:3])
				}
			}
			if u.kind == restoreNone {
				continue
			}
			for y := -3; y < high+3; y++ {
				line, copied := line(y), s.source[(y+3)*boxStride:][:w+6]
				right := min(width-until, 3)
				copy(copied[3:], line[from:until+right])
				for i := range 3 - right {
					copied[w+5-i] = line[width-1]
				}
				switch inside := top+y == max(0, min(top+y, height-1)) && y >= 0 && y < high; {
				case from == 0:
					copied[0], copied[1], copied[2] = line[0], line[0], line[0]
				case inside:
					copy(copied[:3], before[y+3][:])
				case top+y >= height && top+high == height:
					copy(copied[:3], before[high+2][:]) // the last row again
				case top+y < 0:
					copy(copied[:3], before[3][:])
				default:
					copy(copied[:3], line[from-3:])
				}
			}
			if u.kind == restoreWiener {
				s.wiener(out, stride, w, high, u, d.seq.depth)
			} else {
				s.guided(out, stride, w, high, u, d.seq.depth)
			}
		}
	}
}

// wiener filters rows and then columns with seven symmetric weights (7.17.4).
func (s *boxes) wiener(to []uint16, stride, w, h int, u *unit, depth int) {
	taps := func(c [3]int8) (a, b, d, middle int32) {
		a, b, d = int32(c[0]), int32(c[1]), int32(c[2])
		return a, b, d, 128 - 2*(a+b+d)
	}
	round := uint(3)
	if depth == 12 {
		round = 5
	}
	least := -int32(1) << (depth + 6 - int(round))
	most := int32(1)<<(depth+8-int(round)) - 1 + least
	t0, t1, t2, t3 := taps(u.wiener[1])
	half := int32(1) << round >> 1
	for y := range h + 6 {
		in, out := s.source[y*boxStride:][:w+6], s.between[y*boxStride:][:w]
		for x := range out {
			f := in[x : x+7 : x+7]
			v := t0*(int32(f[0])+int32(f[6])) + t1*(int32(f[1])+int32(f[5])) + t2*(int32(f[2])+int32(f[4])) + t3*int32(f[3])
			out[x] = int16(max(least, min((v+half)>>(round&31), most)))
		}
	}
	t0, t1, t2, t3 = taps(u.wiener[0])
	round = 14 - round
	half = int32(1) << round >> 1
	top := int32(1)<<depth - 1
	for y := range h {
		line := func(i int) []int16 { return s.between[(y+i)*boxStride:][:w] }
		a, b, c, d, e, f, g := line(0), line(1), line(2), line(3), line(4), line(5), line(6)
		out := to[y*stride:][:w]
		for x := range out {
			v := t0*(int32(a[x])+int32(g[x])) + t1*(int32(b[x])+int32(f[x])) + t2*(int32(c[x])+int32(e[x])) + t3*int32(d[x])
			out[x] = uint16(max(0, min((v+half)>>(round&31), top)))
		}
	}
}

// guided mixes a unit with one or two smoothed copies of it (7.17.2).
func (s *boxes) guided(to []uint16, stride, w, h int, u *unit, depth int) {
	p := &sgrParams[u.set]
	w0, w1 := int32(u.guided[0]), int32(u.guided[1])
	w2 := 128 - w0 - w1
	own := w1
	for pass := range 2 {
		if p[pass*2] == 0 {
			own += [2]int32{w0, w2}[pass]
			continue
		}
		s.box(pass, w, h, int(p[pass*2]), int(p[pass*2+1]), depth)
	}
	top := int32(1)<<depth - 1
	for y := range h {
		in, out := s.source[(y+3)*boxStride+3:][:w], to[y*stride:][:w]
		one, two := s.flat[0][y*boxStride:][:w], s.flat[1][y*boxStride:][:w]
		switch {
		case p[0] == 0:
			for x, v := range in {
				out[x] = uint16(max(0, min((own*int32(v)<<4+w2*two[x]+1<<10)>>11, top)))
			}
		case p[2] == 0:
			for x, v := range in {
				out[x] = uint16(max(0, min((own*int32(v)<<4+w0*one[x]+1<<10)>>11, top)))
			}
		default:
			for x, v := range in {
				out[x] = uint16(max(0, min((own*int32(v)<<4+w0*one[x]+w2*two[x]+1<<10)>>11, top)))
			}
		}
	}
}

// box smooths where the samples around differ little (7.17.3).
func (s *boxes) box(pass, w, h, r, eps, depth int) {
	n := (2*r + 1) * (2*r + 1)
	scale := uint64((1<<20 + n*n*eps/2) / (n * n * eps))
	over := int64((1<<12 + n/2) / n)
	less := uint(depth-8) & 15
	step := 2 - pass // the first pass uses every other row
	sums, squares := s.sums[0][:w+6], s.sums[1][:w+6]
	for y := -1; y <= h; y += step {
		if y == -1 || step > 1 {
			clear(sums)
			clear(squares)
			for dy := -r; dy <= r; dy++ {
				for x, v := range s.source[(y+3+dy)*boxStride:][:w+6] {
					sums[x] += int32(v)
					squares[x] += int32(v) * int32(v)
				}
			}
		} else {
			gone, come := s.source[(y+2-r)*boxStride:][:w+6], s.source[(y+3+r)*boxStride:][:w+6]
			for x, v := range come {
				g := int32(gone[x])
				sums[x] += int32(v) - g
				squares[x] += int32(v)*int32(v) - g*g
			}
		}
		sum, square := int32(0), int32(0)
		for x := 2 - r; x < 2+r; x++ {
			sum += sums[x]
			square += squares[x]
		}
		a, b := s.a[(y+1)*boxStride:][:w+2], s.b[(y+1)*boxStride:][:w+2]
		in, inSquares := sums[2+r:][:w+2], squares[2+r:][:w+2]
		out, outSquares := sums[2-r:][:w+2], squares[2-r:][:w+2]
		for x := range a {
			sum += in[x]
			square += inSquares[x]
			v, m := int64(square), int64(sum)
			if less > 0 {
				v = (v + 1<<(2*less)>>1) >> (2 * less & 31)
				m = (m + 1<<less>>1) >> less
			}
			spread := uint64(max(0, v*int64(n)-m*m))
			z := (spread*scale + 1<<19) >> 20
			weight := int64(1)
			if z >= 255 {
				weight = 256
			} else if z > 0 {
				weight = int64(shares[z])
			}
			a[x] = int32(weight)
			b[x] = int32(((256-weight)*int64(sum)*over + 1<<11) >> 12)
			sum -= out[x]
			square -= outSquares[x]
		}
	}
	for y := range h {
		in, out := s.source[(y+3)*boxStride+3:][:w], s.flat[pass][y*boxStride:][:w]
		line := func(all *[(stripeHigh + 2) * boxStride]int32, i int) []int32 { return all[(y+i)*boxStride:][:w+2] }
		switch {
		case pass == 1:
			a0, a1, a2, b0, b1, b2 := line(&s.a, 0), line(&s.a, 1), line(&s.a, 2), line(&s.b, 0), line(&s.b, 1), line(&s.b, 2)
			for x, v := range in {
				a := 3*(a0[x]+a0[x+2]+a2[x]+a2[x+2]) + 4*(a0[x+1]+a1[x]+a1[x+1]+a1[x+2]+a2[x+1])
				b := 3*(b0[x]+b0[x+2]+b2[x]+b2[x+2]) + 4*(b0[x+1]+b1[x]+b1[x+1]+b1[x+2]+b2[x+1])
				out[x] = (a*int32(v) + b + 1<<8) >> 9
			}
		case y&1 == 0:
			a0, a2, b0, b2 := line(&s.a, 0), line(&s.a, 2), line(&s.b, 0), line(&s.b, 2)
			for x, v := range in {
				a := 5*(a0[x]+a0[x+2]+a2[x]+a2[x+2]) + 6*(a0[x+1]+a2[x+1])
				b := 5*(b0[x]+b0[x+2]+b2[x]+b2[x+2]) + 6*(b0[x+1]+b2[x+1])
				out[x] = (a*int32(v) + b + 1<<8) >> 9
			}
		default:
			a1, b1 := line(&s.a, 1), line(&s.b, 1)
			for x, v := range in {
				a := 5*(a1[x]+a1[x+2]) + 6*a1[x+1]
				b := 5*(b1[x]+b1[x+2]) + 6*b1[x+1]
				out[x] = (a*int32(v) + b + 1<<7) >> 8
			}
		}
	}
}

// shares is how much of the original stays, in 256ths, by how much its surroundings vary.
var shares = func() (s [256]uint16) {
	for z := range s {
		s[z] = uint16((z<<8 + z/2) / (z + 1))
	}
	return s
}()
