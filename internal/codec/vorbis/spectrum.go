package vorbis

import (
	"math"
	"slices"
	"sort"
	"sync"
)

func sortBy[T any](s []T, less func(a, b T) bool) {
	sort.Slice(s, func(i, j int) bool { return less(s[i], s[j]) })
}

// floor is a type 1 floor: points joined by straight lines in decibels.
type floor struct {
	parts   []int
	classes []class
	times   int
	xs      []int
	// order sorts the points; low and high are each point's neighbours among the earlier.
	order, low, high []int
}

type class struct {
	dims, bits, master int
	books              [8]int
}

func readFloor(r *reader, books int) (f floor, err error) {
	bad := damaged("floor")
	most := -1
	for range r.bits(5) {
		c := r.bits(4)
		f.parts = append(f.parts, c)
		most = max(most, c)
	}
	for range most + 1 {
		c := class{dims: r.bits(3) + 1, bits: r.bits(2)}
		if c.bits > 0 {
			if c.master = r.bits(8); c.master >= books {
				return f, bad
			}
		}
		for i := range 1 << c.bits {
			if c.books[i] = r.bits(8) - 1; c.books[i] >= books {
				return f, bad
			}
		}
		f.classes = append(f.classes, c)
	}
	f.times = r.bits(2) + 1
	wide := r.bits(4)
	f.xs = []int{0, 1 << wide}
	for _, p := range f.parts {
		for range f.classes[p].dims {
			f.xs = append(f.xs, r.bits(wide))
		}
	}
	if len(f.xs) > 65 {
		return f, bad
	}
	f.low, f.high = make([]int, len(f.xs)), make([]int, len(f.xs))
	for i := range f.xs {
		f.order = append(f.order, i)
		if i < 2 {
			continue
		}
		f.high[i] = 1
		for j := range i {
			switch x := f.xs[j]; {
			case x == f.xs[i]:
				return f, bad
			case x < f.xs[i] && x > f.xs[f.low[i]]:
				f.low[i] = j
			case x > f.xs[i] && x < f.xs[f.high[i]]:
				f.high[i] = j
			}
		}
	}
	slices.SortFunc(f.order, func(a, b int) int { return f.xs[a] - f.xs[b] })
	return f, nil
}

// read reads the points' heights into y, and whether the channel has sound at all. A point
// that lies on the line between its neighbours is marked by a negative height.
func (f *floor) read(r *reader, books []book, y *[65]int32) bool {
	if r.bits(1) == 0 || r.over() {
		return false
	}
	reach := [4]int{256, 128, 86, 64}[f.times-1]
	wide := [4]int{8, 7, 7, 6}[f.times-1]
	y[0], y[1] = int32(r.bits(wide)), int32(r.bits(wide))
	at := 2
	for _, p := range f.parts {
		c := &f.classes[p]
		which := 0
		if c.bits > 0 {
			if which = books[c.master].entry(r); which < 0 {
				return false
			}
		}
		for range c.dims {
			b := c.books[which&(1<<c.bits-1)]
			which >>= c.bits
			y[at] = 0
			if b >= 0 {
				v := books[b].entry(r)
				if v < 0 {
					return false
				}
				y[at] = int32(v)
			}
			at++
		}
	}
	// Each height is coded as its distance from the line between its neighbours.
	on := [65]bool{0: true, 1: true}
	for i := 2; i < len(f.xs); i++ {
		lo, hi := f.low[i], f.high[i]
		guess := line(f.xs[lo], f.xs[hi], int(y[lo]), int(y[hi]), f.xs[i])
		v := int(y[i])
		above, below := reach-guess, guess
		room := 2 * min(above, below)
		if v == 0 {
			y[i] = int32(guess)
			continue
		}
		on[lo], on[hi], on[i] = true, true, true
		switch {
		case v >= room && above > below:
			v = v - below + guess
		case v >= room:
			v = guess - v + above - 1
		case v&1 == 1:
			v = guess - (v+1)/2
		default:
			v = guess + v/2
		}
		// Some encoders overshoot; what follows is coded from the overshot height.
		y[i] = int32(v & 0x7fff)
	}
	for i := range f.xs {
		if !on[i] {
			y[i] = -1
		}
	}
	return true
}

func line(x0, x1, y0, y1, x int) int {
	dy := y1 - y0
	off := max(dy, -dy) * (x - x0) / (x1 - x0)
	if dy < 0 {
		return y0 - off
	}
	return y0 + off
}

var decibels = sync.OnceValue(func() *[256]float32 {
	var t [256]float32
	for i := range t {
		// The specification's table is this curve: 0 dB at the top, 140 below at the bottom.
		t[i] = float32(math.Pow(10, float64(i-255)*140/256/20))
	}
	return &t
})

// apply multiplies the residue by the floor's curve.
func (f *floor) apply(x []float32, y *[65]int32) {
	table := decibels()
	times := f.times
	lx, ly := 0, min(255, int(y[0])*times)
	for _, i := range f.order[1:] {
		if y[i] < 0 {
			continue
		}
		hx, hy := f.xs[i], min(255, int(y[i])*times)
		if lx < len(x) {
			draw(x[lx:min(hx, len(x))], hx-lx, ly, hy, table)
		}
		lx, ly = hx, hy
	}
	if lx < len(x) {
		g := table[ly&255]
		for i := range x[lx:] {
			x[lx+i] *= g
		}
	}
}

// draw is the specification's line in whole numbers, over wide places from y0 to y1.
func draw(x []float32, wide, y0, y1 int, table *[256]float32) {
	dy := y1 - y0
	base := dy / wide
	step := base + 1
	if dy < 0 {
		step = base - 1
	}
	rest := max(dy, -dy) - max(base, -base)*wide
	y, e := y0, 0
	for i := range x {
		x[i] *= table[y&255]
		if e += rest; e >= wide {
			e -= wide
			y += step
		} else {
			y += base
		}
	}
}

// residue is how the spectrum within the floor is coded: in partitions, each of a kind that
// says which books refine it in up to eight passes.
type residue struct {
	kind, from, to, size, kinds, master int
	books                               [][8]int
}

func (d *decoder) readResidue(r *reader, kind int) (s residue, err error) {
	bad := damaged("residue")
	s = residue{kind: kind, from: r.bits(24), to: r.bits(24), size: r.bits(24) + 1, kinds: r.bits(6) + 1, master: r.bits(8)}
	if s.to < s.from || s.master >= len(d.books) {
		return s, bad
	}
	if b := &d.books[s.master]; b.dims > 64 || power(s.kinds, b.dims) > max(b.entries, 1)*s.kinds {
		return s, bad
	}
	passes := make([]int, s.kinds)
	for i := range passes {
		passes[i] = r.bits(3)
		if r.bits(1) == 1 {
			passes[i] |= r.bits(5) << 3
		}
	}
	for _, p := range passes {
		var row [8]int
		for i := range row {
			row[i] = -1
			if p>>i&1 == 1 {
				b := r.bits(8)
				if b >= len(d.books) || d.books[b].vectors == nil {
					return s, bad
				}
				row[i] = b
			}
		}
		s.books = append(s.books, row)
	}
	return s, nil
}

func (d *decoder) residue(r *reader, s *residue, planes [][]float32, skip []bool) {
	n := len(planes[0])
	woven := s.kind == 2
	if woven {
		// All channels are one vector, taking turns.
		if !slices.Contains(skip, false) {
			return
		}
		n *= len(planes)
	}
	from, to := min(s.from, n), min(s.to, n)
	parts := (to - from) / s.size
	if parts == 0 {
		return
	}
	rows := len(planes)
	if woven {
		rows = 1
	}
	master := &d.books[s.master]
	per := master.dims
	if need := rows * (parts + per); len(d.kinds) < need {
		d.kinds = make([]uint8, need)
	}
	for pass := range 8 {
		for at := 0; at < parts; at += per {
			if pass == 0 {
				for row := range rows {
					if skip[row] && !woven {
						continue
					}
					v := master.entry(r)
					if v < 0 {
						return
					}
					for i := per - 1; i >= 0; i-- {
						d.kinds[row*(parts+per)+at+i] = uint8(v % s.kinds)
						v /= s.kinds
					}
				}
			}
			for p := at; p < min(at+per, parts); p++ {
				for row := range rows {
					if skip[row] && !woven {
						continue
					}
					b := s.books[d.kinds[row*(parts+per)+p]][pass]
					if b < 0 {
						continue
					}
					ok := false
					place := from + p*s.size
					switch {
					case woven:
						ok = d.books[b].weave(r, planes, place, s.size)
					case s.kind == 1:
						ok = d.books[b].add(r, planes[row][place:place+s.size])
					default:
						ok = d.books[b].stride(r, planes[row][place:place+s.size])
					}
					if !ok {
						return
					}
				}
			}
		}
	}
}

func (b *book) add(r *reader, x []float32) bool {
	for len(x) > 0 {
		e := b.entry(r)
		if e < 0 {
			return false
		}
		v := b.vectors[e*b.dims : (e+1)*b.dims]
		k := min(len(x), len(v))
		for i, w := range v[:k] {
			x[i] += w
		}
		x = x[k:]
	}
	return true
}

func (b *book) stride(r *reader, x []float32) bool {
	step := len(x) / b.dims
	for i := range step {
		e := b.entry(r)
		if e < 0 {
			return false
		}
		for k, w := range b.vectors[e*b.dims : (e+1)*b.dims] {
			x[i+k*step] += w
		}
	}
	return true
}

func (b *book) weave(r *reader, planes [][]float32, at, n int) bool {
	c := len(planes)
	if c == 2 {
		l, m := planes[0], planes[1]
		for end := at + n; at < end; {
			e := b.entry(r)
			if e < 0 {
				return false
			}
			for _, w := range b.vectors[e*b.dims : (e+1)*b.dims] {
				if at >= end {
					break
				}
				if at&1 == 0 {
					l[at>>1] += w
				} else {
					m[at>>1] += w
				}
				at++
			}
		}
		return true
	}
	for end := at + n; at < end; {
		e := b.entry(r)
		if e < 0 {
			return false
		}
		for _, w := range b.vectors[e*b.dims : (e+1)*b.dims] {
			if at >= end {
				break
			}
			planes[at%c][at/c] += w
			at++
		}
	}
	return true
}
