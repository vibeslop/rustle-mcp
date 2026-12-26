package av1

import "math/bits"

// The kinds of transform along one direction.
const (
	cosine = iota
	sine
	plain // the identity
)

// ways is, for each transform type, the kind down the columns and along the rows, and whether
// the result is turned over in each direction.
var ways = [16]struct {
	down, across         uint8
	flipDown, flipAcross bool
}{
	dctDct:           {cosine, cosine, false, false},
	adstDct:          {sine, cosine, false, false},
	dctAdst:          {cosine, sine, false, false},
	adstAdst:         {sine, sine, false, false},
	flipadstDct:      {sine, cosine, true, false},
	dctFlipadst:      {cosine, sine, false, true},
	flipadstFlipadst: {sine, sine, true, true},
	adstFlipadst:     {sine, sine, false, true},
	flipadstAdst:     {sine, sine, true, false},
	idtx:             {plain, plain, false, false},
	vDct:             {cosine, plain, false, false},
	hDct:             {plain, cosine, false, false},
	vAdst:            {sine, plain, false, false},
	hAdst:            {plain, sine, false, false},
	vFlipadst:        {sine, plain, true, false},
	hFlipadst:        {plain, sine, false, true},
}

// transform turns coefficients into differences and adds them to the prediction (7.12.3 and
// 7.13.3). Coefficients are in the first rows and cols of c.values, whose lines are at most 32
// long, and are zero when it is done.
func (c *coefficients) transform(to []uint16, stride, size, kind, rows, cols, depth int, lossless bool) {
	wLog, hLog := int(txWidthLog2[size]), int(txHeightLog2[size])
	w, h := 1<<wLog, 1<<hLog
	line := min(w, 32)
	most := int32(1)<<depth - 1
	if lossless {
		for y := range 4 {
			walsh((*[4]int32)(c.values[y*4:]), 2)
		}
		for x := range 4 {
			walshDown((*[13]int32)(c.values[x:]))
		}
		add(to, stride, c.values[:16], 4, 0, most, false, false)
		return
	}
	rowShift := int(transformRowShift[size])
	uneven := (wLog^hLog)&1 == 1
	// The widest a value may get between the two passes.
	limit := int32(1)<<(max(depth+6, 16)-1) - 1
	if kind == dctDct && rows == 1 && cols == 1 {
		v := int(c.values[0])
		c.values[0] = 0
		if uneven {
			v = (v*2896 + 2048) >> 12
		}
		v = ((v*2896+2048)>>12 + 1<<rowShift>>1) >> rowShift
		v = max(-int(limit)-1, min(v, int(limit)))
		level := int32(((v*2896+2048)>>12 + 8) >> 4)
		for y := range h {
			row := to[y*stride:][:w]
			for x, s := range row {
				row[x] = uint16(min(max(int32(s)+level, 0), most))
			}
		}
		return
	}
	way := &ways[kind]
	turned := c.turned[:w*h]
	across := along(wLog, way.across, cols)
	t := &c.line
	round := int32(1) << rowShift >> 1
	for y := range rows {
		from := c.values[y*line:][:line]
		sum := 0
		for x, v := range from[:cols] {
			if uneven {
				v = int32((int(v)*2896 + 2048) >> 12)
			}
			t[x] = v
			sum += abs(int(v))
		}
		clear(t[cols:w])
		clear(from[:cols])
		if sum+sum>>1+64 < 1<<(depth+7) || way.across == plain {
			across(t[:w])
		} else {
			carefully(t[:w], wLog, way.across, depth+8)
		}
		for x, v := range t[:w] {
			turned[x*h+y] = max(-limit-1, min((v+round)>>rowShift, limit))
		}
	}
	down := along(hLog, way.down, rows)
	for x := range w {
		column := turned[x*h:][:h]
		clear(column[rows:])
		sum := 0
		for _, v := range column[:rows] {
			sum += abs(int(v))
		}
		if sum+sum>>1+64 < int(limit) || way.down == plain {
			down(column)
		} else {
			carefully(column, hLog, way.down, max(depth+6, 16))
		}
		for y, v := range column {
			c.after[y<<wLog+x] = v
		}
	}
	add(to, stride, c.after[:w*h], w, 4, most, way.flipDown, way.flipAcross)
}

// add adds differences, down bits larger than they should be.
func add(to []uint16, stride int, from []int32, w, down int, most int32, flipDown, flipAcross bool) {
	round := int32(1) << down >> 1
	h := len(from) / w
	for y := range h {
		at := y
		if flipDown {
			at = h - 1 - y
		}
		row, f := to[at*stride:][:w], from[y*w:][:w]
		if flipAcross {
			for x, v := range f {
				p := &row[w-1-x]
				*p = uint16(min(max(int32(*p)+(v+round)>>down, 0), most))
			}
			continue
		}
		for x, v := range f {
			row[x] = uint16(min(max(int32(row[x])+(v+round)>>down, 0), most))
		}
	}
	if down == 0 {
		clear(from)
	}
}

// along is the transform of one line with coefficients in its first places.
func along(log int, kind uint8, places int) func([]int32) {
	if kind == plain {
		return [4]func([]int32){plain4, plain8, plain16, plain32}[log-2]
	}
	small := places <= 4
	switch log {
	case 2:
		if kind == sine {
			return adst4
		}
		return func(t []int32) { dct4((*[4]int32)(t)) }
	case 3:
		switch {
		case kind == sine:
			return func(t []int32) { adst8((*[8]int32)(t)) }
		case small:
			return func(t []int32) { dct8x4((*[8]int32)(t)) }
		}
		return func(t []int32) { dct8((*[8]int32)(t)) }
	case 4:
		switch {
		case kind == sine && places <= 8:
			return func(t []int32) { adst16x8((*[16]int32)(t)) }
		case kind == sine:
			return func(t []int32) { adst16((*[16]int32)(t)) }
		case small:
			return func(t []int32) { dct16x4((*[16]int32)(t)) }
		case places <= 8:
			return func(t []int32) { dct16x8((*[16]int32)(t)) }
		}
		return func(t []int32) { dct16((*[16]int32)(t)) }
	case 5:
		switch {
		case places <= 8:
			return func(t []int32) { dct32x8((*[32]int32)(t)) }
		case places <= 16:
			return func(t []int32) { dct32x16((*[32]int32)(t)) }
		}
		return func(t []int32) { dct32((*[32]int32)(t)) }
	}
	if places <= 8 {
		return func(t []int32) { dct64x8((*[64]int32)(t)) }
	}
	return func(t []int32) { dct64x32((*[64]int32)(t)) }
}

func plain4(t []int32) {
	for i, v := range t {
		t[i] = int32((int(v)*5793 + 2048) >> 12)
	}
}

func plain8(t []int32) {
	for i := range t {
		t[i] *= 2
	}
}

func plain16(t []int32) {
	for i, v := range t {
		t[i] = int32((int(v)*11586 + 2048) >> 12)
	}
}

func plain32(t []int32) {
	for i := range t {
		t[i] *= 4
	}
}

// adst4 is the sine transform for four (7.13.2.6).
func adst4(t []int32) {
	a, b, c, d := int(t[0]), int(t[1])*3344, int(t[2]), int(t[3])
	s0 := 1321*a + 3803*c + 2482*d
	s1 := 2482*a - 1321*c - 3803*d
	t[0] = int32((s0 + b + 2048) >> 12)
	t[1] = int32((s1 + b + 2048) >> 12)
	t[2] = int32((3344*(a-c+d) + 2048) >> 12)
	t[3] = int32((s0 + s1 - b + 2048) >> 12)
}

// walsh is the transform of blocks without loss (7.13.2.10).
func walsh(t *[4]int32, down int) {
	a, c, d, b := t[0]>>down, t[1]>>down, t[2]>>down, t[3]>>down
	a += c
	d -= b
	e := (a - d) >> 1
	b = e - b
	c = e - c
	t[0], t[1], t[2], t[3] = a-b, b, c, d+c
}

func walshDown(t *[13]int32) {
	line := [4]int32{t[0], t[4], t[8], t[12]}
	walsh(&line, 0)
	t[0], t[4], t[8], t[12] = line[0], line[1], line[2], line[3]
}

// carefully is a sine or cosine transform as the specification has it, with sums held to a
// number of bits. Only extreme coefficients need that; the functions in lines.go leave it out.
func carefully(t []int32, n int, kind uint8, width int) {
	most := int32(1)<<(width-1) - 1
	turn := func(a, b, angle int, flip bool) {
		c, s := cos128(angle), cos128(angle-64)
		x := int32((int(t[a])*c - int(t[b])*s + 2048) >> 12)
		y := int32((int(t[a])*s + int(t[b])*c + 2048) >> 12)
		if flip {
			x, y = y, x
		}
		t[a], t[b] = x, y
	}
	sums := func(a, b int, flip bool) {
		if flip {
			a, b = b, a
		}
		x, y := t[a], t[b]
		t[a], t[b] = max(-most-1, min(x+y, most)), max(-most-1, min(x-y, most))
	}
	if kind == cosine {
		carefulCosine(t, n, turn, sums)
		return
	}
	if n == 2 {
		adst4(t)
		return
	}
	size := 1 << n
	var from [16]int32
	copy(from[:], t)
	for i := range size {
		if i&1 == 1 {
			t[i] = from[i-1]
		} else {
			t[i] = from[size-i-1]
		}
	}
	for i := range size / 2 {
		turn(2*i, 2*i+1, 64-(1+4*i)*(32>>n), true)
	}
	for i := range size / 2 {
		sums(i, size/2+i, false)
	}
	if n == 4 {
		for i := range 2 {
			turn(8+2*i, 9+2*i, 56-32*i, true)
			turn(13+2*i, 12+2*i, 8+32*i, true)
		}
		for i := range 8 {
			sums(i&4*2+i&3, i&4*2+i&3+4, false)
		}
	}
	for j := 0; j < size; j += 8 {
		for i := range 2 {
			turn(4+j+3*i, 5+j+i, 48-32*i, true)
		}
	}
	for j := 0; j < size; j += 4 {
		for i := range 2 {
			sums(j+i, 2+j+i, false)
		}
	}
	for i := 0; i < size; i += 4 {
		turn(2+i, 3+i, 32, true)
	}
	copy(from[:], t)
	for i := range size {
		v := from[int(bits.Reverse8(uint8(i^i>>1))>>4)>>(4-n)]
		if i&1 == 1 {
			v = -v
		}
		t[i] = v
	}
}

func cos128(angle int) int {
	sign := 1
	if angle &= 255; angle > 128 {
		angle = 256 - angle
	}
	if angle > 64 {
		angle, sign = 128-angle, -1
	}
	return sign * int(cosines[angle])
}

var cosines = [65]int16{
	4096, 4095, 4091, 4085, 4076, 4065, 4052, 4036, 4017, 3996, 3973, 3948, 3920, 3889, 3857, 3822,
	3784, 3745, 3703, 3659, 3612, 3564, 3513, 3461, 3406, 3349, 3290, 3229, 3166, 3102, 3035, 2967,
	2896, 2824, 2751, 2675, 2598, 2520, 2440, 2359, 2276, 2191, 2106, 2019, 1931, 1842, 1751, 1660,
	1567, 1474, 1380, 1285, 1189, 1092, 995, 897, 799, 700, 601, 501, 401, 301, 201, 101, 0,
}

func carefulCosine(t []int32, n int, turn func(a, b, angle int, flip bool), sums func(a, b int, flip bool)) {
	reversed := func(n, x int) int { return int(bits.Reverse8(uint8(x)) >> (8 - n)) }
	var from [64]int32
	copy(from[:], t)
	for i := range t {
		t[i] = from[reversed(n, i)]
	}
	// turns and pairs do one of the specification's steps when the transform is that long.
	turns := func(long, count int, one func(i int)) {
		for i := range count {
			if n >= long {
				one(i)
			}
		}
	}
	// pairs adds and subtracts the ends of runs of `run`, and what is inside them, turning every
	// other run around.
	pairs := func(long, from, run, runs int) {
		for i := range runs {
			for j := range run / 2 {
				if n >= long {
					sums(from+i*run+j, from+i*run+run-1-j, i&1 == 1)
				}
			}
		}
	}
	turns(6, 16, func(i int) { turn(32+i, 63-i, 63-4*reversed(4, i), false) })
	turns(5, 8, func(i int) { turn(16+i, 31-i, 6+reversed(3, 7-i)<<3, false) })
	pairs(6, 32, 2, 16)
	turns(4, 4, func(i int) { turn(8+i, 15-i, 12+reversed(2, 3-i)<<4, false) })
	pairs(5, 16, 2, 8)
	turns(6, 8, func(i int) { turn(62-i>>1*4-i&1, 33+i>>1*4+i&1, 60-16*reversed(2, i>>1)+64*(i&1), true) })
	turns(3, 2, func(i int) { turn(4+i, 7-i, 56-32*i, false) })
	pairs(4, 8, 2, 4)
	turns(5, 4, func(i int) { turn(30-i>>1*4-i&1, 17+i>>1*4+i&1, 24+(i&1)<<6+(1-i>>1)<<5, true) })
	pairs(6, 32, 4, 8)
	turns(2, 2, func(i int) { turn(2*i, 2*i+1, 32+16*i, i == 0) })
	pairs(3, 4, 2, 2)
	turns(4, 2, func(i int) { turn(14-i, 9+i, 48+64*i, true) })
	pairs(5, 16, 4, 4)
	turns(6, 8, func(i int) { turn(61-i>>2*8-i&3, 34+i>>2*8+i&3, 56-i>>2*32+i>>1&1*64, true) })
	pairs(2, 0, 4, 1)
	turns(3, 1, func(int) { turn(6, 5, 32, true) })
	pairs(4, 8, 4, 2)
	turns(5, 4, func(i int) { turn(29-i, 18+i, 48+i>>1*64, true) })
	pairs(6, 32, 8, 4)
	pairs(3, 0, 8, 1)
	turns(4, 2, func(i int) { turn(13-i, 10+i, 32, true) })
	pairs(5, 16, 8, 2)
	turns(6, 8, func(i int) { turn(59-i, 36+i, 48+i>>2*64, true) })
	pairs(4, 0, 16, 1)
	turns(5, 4, func(i int) { turn(27-i, 20+i, 32, true) })
	pairs(6, 32, 16, 2)
	pairs(5, 0, 32, 1)
	turns(6, 8, func(i int) { turn(55-i, 40+i, 32, true) })
	pairs(6, 0, 64, 1)
}
