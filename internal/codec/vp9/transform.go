package vp9

import "math/bits"

// reconstruct turns coefficients back into differences and adds them to the prediction
// (8.6.2, 8.7.2). It leaves the coefficients zero. n is how many of the order were read, and
// extent has the bits of every place with one.
func (c *coder) reconstruct(to []uint16, stride, log, way, n, extent int) {
	side := 4 << log
	from := c.coefficients[:side*side]
	most := int32(1)<<c.h.depth - 1
	if c.h.lossless {
		walsh(from)
		add(to, stride, from, side, 0, most)
		return
	}
	down := min(6, log+4)
	if n == 1 && way == cosines {
		v := int32((int(from[0])*11585 + 8192) >> 14)
		v = int32((int(v)*11585 + 8192) >> 14)
		v = (v + 1<<(down-1)) >> down
		from[0] = 0
		for y := range side {
			row := to[y*stride:][:side]
			for x, s := range row {
				row[x] = uint16(min(max(int32(s)+v, 0), most))
			}
		}
		return
	}
	// Coefficients are in the first of the rows and columns; the rest are zero.
	columns := 1 << bits.Len(uint(extent&(side-1)))
	rows := 1 << bits.Len(uint(extent>>(log+2)))
	turned := c.turned[:side*side]
	across, along := line(log, way&sineAcross != 0, columns), line(log, way&sineDown != 0, rows)
	for y := range rows {
		row := from[y*side:][:side]
		across(row)
		for x, v := range row {
			turned[x*side+y] = v
		}
		clear(row)
	}
	for x := range side {
		column := turned[x*side:][:side]
		along(column)
		for y, v := range column {
			from[y*side+x] = v
		}
	}
	clear(turned)
	add(to, stride, from, side, down, most)
}

// add adds differences, down bits larger than they should be, and clears them.
func add(to []uint16, stride int, from []int32, side, down int, most int32) {
	round := int32(1) << down >> 1
	for y := range side {
		row, f := to[y*stride:][:side], from[y*side:][:side]
		for x, v := range f {
			row[x] = uint16(min(max(int32(row[x])+(v+round)>>down, 0), most))
		}
		clear(f)
	}
}

// line is the transform for one row or column with coefficients in its first places.
func line(log int, sine bool, places int) func([]int32) {
	switch {
	case log == 0 && sine:
		return adst4
	case log == 0:
		return func(t []int32) { dct4((*[4]int32)(t)) }
	case log == 1 && sine:
		return func(t []int32) { adst8((*[8]int32)(t)) }
	case log == 1 && places <= 4:
		return func(t []int32) { dct8x4((*[8]int32)(t)) }
	case log == 1:
		return func(t []int32) { dct8((*[8]int32)(t)) }
	case log == 2 && sine:
		return func(t []int32) { adst16((*[16]int32)(t)) }
	case log == 2 && places <= 4:
		return func(t []int32) { dct16x4((*[16]int32)(t)) }
	case log == 2 && places <= 8:
		return func(t []int32) { dct16x8((*[16]int32)(t)) }
	case log == 2:
		return func(t []int32) { dct16((*[16]int32)(t)) }
	case places <= 8:
		return func(t []int32) { dct32x8((*[32]int32)(t)) }
	case places <= 16:
		return func(t []int32) { dct32x16((*[32]int32)(t)) }
	}
	return func(t []int32) { dct32((*[32]int32)(t)) }
}

// adst4 is the sine transform for four (8.7.1.6).
func adst4(t []int32) {
	a, b, c, d := int(t[0]), int(t[1]), int(t[2]), int(t[3])
	x0 := 5283*a + 15212*c + 9929*d
	x1 := 9929*a - 5283*c - 15212*d
	x2 := 13377 * (a - c + d)
	x3 := 13377 * b
	t[0] = int32((x0 + x3 + 8192) >> 14)
	t[1] = int32((x1 + x3 + 8192) >> 14)
	t[2] = int32((x2 + 8192) >> 14)
	t[3] = int32((x0 + x1 - x3 + 8192) >> 14)
}

// walsh is the transform of frames without loss (8.7.1.10).
func walsh(t []int32) {
	turn := func(i, step int, down int) {
		a, c, d, b := t[i]>>down, t[i+step]>>down, t[i+2*step]>>down, t[i+3*step]>>down
		a += c
		d -= b
		e := (a - d) >> 1
		b = e - b
		c = e - c
		t[i], t[i+step], t[i+2*step], t[i+3*step] = a-b, b, c, d+c
	}
	for i := range 4 {
		turn(4*i, 1, 2)
	}
	for i := range 4 {
		turn(i, 4, 0)
	}
}
