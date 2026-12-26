package opus

import (
	"math"
	"math/bits"
	"sync"
)

// allocate shares the frame's bits out among the bands (RFC 6716, section 4.3.3): the
// decoder has to arrive at exactly what the encoder did, so this follows the reference
// step by step. It returns whether the channels are coded separately and what is left over.
func (c *celt) allocate(r *reader, total, trim int) (dual bool, balance int) {
	start, end, size, channels := c.start, c.end, c.size, c.stream
	total = max(total, 0)
	skipFrom := start
	skipBit := 0
	if total >= 8 {
		skipBit = 8
	}
	total -= skipBit
	intensityBits, dualBits := 0, 0
	if channels == 2 {
		intensityBits = log2Frac[end-start]
		if intensityBits > total {
			intensityBits = 0
		} else {
			total -= intensityBits
			if total >= 8 {
				dualBits = 8
			}
			total -= dualBits
		}
	}
	var low, high, floor, tilt [bands]int
	width := func(i int) int { return celtBands[i+1] - celtBands[i] }
	for j := start; j < end; j++ {
		floor[j] = max(channels<<3, 3*width(j)<<size<<3>>4)
		tilt[j] = channels * width(j) * (trim - 5 - size) * (end - j - 1) * (1 << (size + 3)) >> 6
		if width(j)<<size == 1 {
			tilt[j] -= channels << 3
		}
	}
	row := func(q, j int) int { return channels * width(j) * int(celtAllocation[q*bands+j]) << size >> 2 }
	lo, hi := 1, 10
	for lo <= hi {
		mid := (lo + hi) >> 1
		sum, done := 0, false
		for j := end - 1; j >= start; j-- {
			b := row(mid, j)
			if b > 0 {
				b = max(0, b+tilt[j])
			}
			b += c.boost[j]
			if b >= floor[j] || done {
				done = true
				sum += min(b, c.limit[j])
			} else if b >= channels<<3 {
				sum += channels << 3
			}
		}
		if sum > total {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	hi = lo
	lo--
	for j := start; j < end; j++ {
		a, b := row(lo, j), c.limit[j]
		if hi < 11 {
			b = row(hi, j)
		}
		if a > 0 {
			a = max(0, a+tilt[j])
		}
		if b > 0 {
			b = max(0, b+tilt[j])
		}
		if lo > 0 {
			a += c.boost[j]
		}
		b += c.boost[j]
		if c.boost[j] > 0 {
			skipFrom = j
		}
		low[j], high[j] = a, max(0, b-a)
	}

	// Between the two rows of the table, in 64ths.
	least := channels << 3
	stereo := channels - 1
	lo, hi = 0, 64
	for range 6 {
		mid := (lo + hi) >> 1
		sum, done := 0, false
		for j := end - 1; j >= start; j-- {
			b := low[j] + mid*high[j]>>6
			if b >= floor[j] || done {
				done = true
				sum += min(b, c.limit[j])
			} else if b >= least {
				sum += least
			}
		}
		if sum > total {
			hi = mid
		} else {
			lo = mid
		}
	}
	sum, done := 0, false
	share := &c.pulses
	for j := end - 1; j >= start; j-- {
		b := low[j] + lo*high[j]>>6
		if b < floor[j] && !done {
			if b >= least {
				b = least
			} else {
				b = 0
			}
		} else {
			done = true
		}
		share[j] = min(b, c.limit[j])
		sum += share[j]
	}
	// The highest bands may be left out.
	coded := end
	for ; ; coded-- {
		j := coded - 1
		if j <= skipFrom {
			total += skipBit
			break
		}
		left := total - sum
		span := celtBands[coded] - celtBands[start]
		per := left / span
		left -= span * per
		rest := max(left-(celtBands[j]-celtBands[start]), 0)
		b := share[j] + per*width(j) + rest
		if b >= max(floor[j], least+8) {
			if r.bit(1) {
				break
			}
			sum += 8
			b -= 8
		}
		sum -= share[j] + intensityBits
		if intensityBits > 0 {
			intensityBits = log2Frac[j-start]
		}
		sum += intensityBits
		if b >= least {
			sum += least
			share[j] = least
		} else {
			share[j] = 0
		}
	}
	c.coded = coded
	c.intensity = 0
	if intensityBits > 0 {
		c.intensity = start + int(r.uniform(uint32(coded+1-start)))
	}
	if c.intensity <= start {
		total += dualBits
		dualBits = 0
	}
	if dualBits > 0 {
		dual = r.bit(1)
	}
	left := total - sum
	span := celtBands[coded] - celtBands[start]
	per := left / span
	left -= span * per
	for j := start; j < coded; j++ {
		more := min(left, width(j))
		share[j] += per*width(j) + more
		left -= more
	}

	// Each band's share is split between its energy and its shape.
	j := start
	for ; j < coded; j++ {
		n := width(j) << size
		share[j] += balance
		over := 0
		if n > 1 {
			over = max(share[j]-c.limit[j], 0)
			share[j] -= over
			den := channels * n
			if channels == 2 && n > 2 && !dual && j < c.intensity {
				den++
			}
			logN := den * (celtLogN[j] + size<<3)
			offset := logN>>1 - den*21
			if n == 2 {
				offset += den << 3 >> 2
			}
			if share[j]+offset < den*2<<3 {
				offset += logN >> 2
			} else if share[j]+offset < den*3<<3 {
				offset += logN >> 3
			}
			fine := max(0, (share[j]+offset+den<<2)/(den<<3))
			if channels*fine > share[j]>>3 {
				fine = share[j] >> stereo >> 3
			}
			fine = min(fine, 8)
			c.fine[j] = fine
			c.first[j] = fine*(den<<3) >= share[j]+offset
			share[j] -= channels * fine << 3
		} else {
			over = max(0, share[j]-channels<<3)
			share[j] -= over
			c.fine[j] = 0
			c.first[j] = true
		}
		if over > 0 {
			more := min(over>>(stereo+3), 8-c.fine[j])
			c.fine[j] += more
			c.first[j] = more*channels<<3 >= over-balance
			over -= more * channels << 3
		}
		balance = over
	}
	left = balance
	for ; j < end; j++ {
		c.fine[j] = share[j] >> stereo >> 3
		share[j] = 0
		c.first[j] = c.fine[j] < 1
	}
	return dual, left
}

// bandReader is what the pieces of a band share while its shape is read.
type bandReader struct {
	*reader
	c         *celt
	band      int
	spread    int
	change    int
	remaining int
}

// shapes reads what each band looks like, as pulses on a unit sphere (section 4.3.4).
func (c *celt) shapes(r *reader, blocks int, dual bool, total, balance int) {
	n := short << c.size
	stream := c.stream
	b := bandReader{reader: r, c: c, spread: c.spread}
	norm, norm2 := c.norm[:100<<c.size], c.norm[100<<c.size:]
	lowest := celtBands[c.start] << c.size
	from, moving := 0, true
	for i := c.start; i < c.end; i++ {
		at := celtBands[i] << c.size
		width := celtBands[i+1]<<c.size - at
		x := c.x[at : at+width]
		var y []float32
		if stream == 2 {
			y = c.x[n+at : n+at+width]
		}
		tell := r.tellFrac()
		if i != c.start {
			balance -= tell
		}
		b.remaining = total - tell - 1
		share := 0
		if i < c.coded {
			now := balance / min(3, c.coded-i)
			share = max(0, min(16383, b.remaining+1, c.pulses[i]+now))
		}
		if (at-width >= lowest || i == c.start+1) && (moving || from == 0) {
			from = i
		}
		if i == c.start+1 {
			// The second band is wider than the first, so what it is filled from is
			// lengthened with its own end (RFC 8251, section 9).
			first := at - lowest
			for _, s := range [][]float32{norm, norm2} {
				if more := width - first; more > 0 && len(s) >= at+more {
					copy(s[at:at+more], s[at-more:at])
				}
			}
		}
		b.band, b.change = i, c.resolution[i]
		fold := -1
		all := uint(1)<<blocks - 1
		mx, my := all, all
		if from != 0 && (c.spread != 3 || blocks > 1 || b.change < 0) {
			fold = max(lowest, celtBands[from]<<c.size-width)
			first := from - 1
			for celtBands[first]<<c.size > fold {
				first--
			}
			last := from
			for last < i && celtBands[last]<<c.size < fold+width {
				last++
			}
			mx, my = 0, 0
			for k := first; k < last; k++ {
				mx |= uint(c.masks[k*stream])
				my |= uint(c.masks[k*stream+stream-1])
			}
		}
		if dual && i == c.intensity {
			dual = false
			for j := lowest; j < at; j++ {
				norm[j] = (norm[j] + norm2[j]) / 2
			}
		}
		var low, low2 []float32
		if fold >= 0 {
			low, low2 = norm[fold:fold+width], norm2[fold:min(fold+width, len(norm2))]
		}
		if dual {
			mx = b.read(x, nil, share/2, blocks, low, c.size, norm[at:at+width], 0, 1, mx)
			my = b.read(y, nil, share/2, blocks, low2, c.size, norm2[at:at+width], 0, 1, my)
		} else {
			mx = b.read(x, y, share, blocks, low, c.size, norm[at:at+width], 0, 1, mx|my)
			my = mx
		}
		c.masks[i*stream] = uint8(mx)
		c.masks[i*stream+stream-1] = uint8(my)
		balance += c.pulses[i] + tell
		moving = share > width<<3
	}
}

func mul16(a, b int) int { return (16384 + int(int16(a))*int(int16(b))) >> 15 }

func exactCos(x int) int {
	y := (4096 + x*x) >> 13
	return 1 + 32767 - y + mul16(y, -7651+mul16(y, 8277+mul16(-626, y)))
}

func exactTan(side, mid int) int {
	lc, ls := bits.Len(uint(mid)), bits.Len(uint(side))
	mid <<= 15 - lc
	side <<= 15 - ls
	return (ls-lc)<<11 + mul16(side, mul16(side, -2597)+7932) - mul16(mid, mul16(mid, -2597)+7932)
}

var exp2Table = [8]int{16384, 17866, 19483, 21247, 23170, 25267, 27554, 30048}
var spreadIn = [16]uint{0, 1, 1, 1, 2, 3, 3, 3, 2, 3, 3, 3, 2, 3, 3, 3}
var spreadOut = [16]uint{0x00, 0x03, 0x0C, 0x0F, 0x30, 0x33, 0x3C, 0x3F, 0xC0, 0xC3, 0xCC, 0xCF, 0xF0, 0xF3, 0xFC, 0xFF}

// read reads one band, or half of one: a band too rich for one codebook is split in two with
// the angle between them, and a stereo band into its middle and side. low is the part of the
// spectrum below that a band without pulses is filled from. It returns which of the short
// blocks got something.
func (b *bandReader) read(x, y []float32, share, blocks int, low []float32, size int, lowOut []float32, level int, gain float32, fill uint) uint {
	c := b.c
	n := len(x)
	stereo := y != nil
	if n == 1 {
		for _, v := range [][]float32{x, y} {
			if v == nil {
				break
			}
			v[0] = 1
			if b.remaining >= 8 {
				if b.raw(1) == 1 {
					v[0] = -1
				}
				b.remaining -= 8
			}
		}
		if lowOut != nil {
			lowOut[0] = x[0]
		}
		return 1
	}
	n0, long := n, blocks == 1
	each := n / blocks
	joined, divided := 0, 0
	if !stereo && level == 0 {
		change := b.change
		if change > 0 {
			joined = change
		}
		if low != nil && (joined > 0 || each&1 == 0 && change < 0 || blocks > 1) {
			low = c.scratch[:copy(c.scratch[:], low[:n])]
		}
		for k := range joined {
			if low != nil {
				haar(low[:n>>k<<k], 1<<k)
			}
			fill = spreadIn[fill&15] | spreadIn[fill>>4&15]<<2
		}
		blocks >>= joined
		each <<= joined
		for each&1 == 0 && change < 0 {
			if low != nil {
				haar(low, blocks)
			}
			fill |= fill << blocks
			blocks <<= 1
			each >>= 1
			divided++
			change++
		}
		if blocks > 1 && low != nil {
			c.gather(low, each>>joined, blocks<<joined, long)
		}
	}
	blocks0, each0 := blocks, each

	cache := cacheBits[cacheIndex[(size+1)*bands+b.band]:]
	split := stereo
	if !stereo && size != -1 && share > int(cache[cache[0]])+12 && n > 2 {
		split = true
		n >>= 1
		x, y = x[:n], x[n:]
		size--
		if blocks == 1 {
			fill = fill&1 | fill<<1
		}
		blocks = (blocks + 1) >> 1
	}
	var mask uint
	var mid, side float32
	flip := false
	if split {
		cap := celtLogN[b.band] + size*8
		offset := cap>>1 - 4
		if stereo && n == 2 {
			offset = cap>>1 - 16
		}
		steps := angleSteps(n, share, offset, cap, stereo)
		if stereo && b.band >= c.intensity {
			steps = 1
		}
		tell := b.tellFrac()
		angle := 0
		if steps != 1 {
			switch {
			case stereo && n > 2:
				half := steps / 2
				ft := 3*(half+1) + half
				fs := int(b.decode(uint32(ft)))
				if fs < (half+1)*3 {
					angle = fs / 3
					b.update(uint32(3*angle), uint32(3*angle+3), uint32(ft))
				} else {
					angle = half + 1 + fs - (half+1)*3
					b.update(uint32(fs), uint32(fs+1), uint32(ft))
				}
			case blocks0 > 1 || stereo:
				angle = int(b.uniform(uint32(steps + 1)))
			default:
				half := steps >> 1
				ft := (half + 1) * (half + 1)
				fm := int(b.decode(uint32(ft)))
				var fs, fl int
				if fm < half*(half+1)>>1 {
					angle = (isqrt(8*fm+1) - 1) >> 1
					fs = angle + 1
					fl = angle * (angle + 1) >> 1
				} else {
					angle = (2*(steps+1) - isqrt(8*(ft-fm-1)+1)) >> 1
					fs = steps + 1 - angle
					fl = ft - (steps+1-angle)*(steps+2-angle)>>1
				}
				b.update(uint32(fl), uint32(fl+fs), uint32(ft))
			}
			angle = angle * 16384 / steps
		} else if stereo {
			flip = share > 2<<3 && b.remaining > 2<<3 && b.bit(2)
		}
		used := b.tellFrac() - tell
		share -= used
		full := fill
		var imid, iside, delta int
		switch angle {
		case 0:
			imid = 32767
			fill &= 1<<blocks - 1
			delta = -16384
		case 16384:
			iside = 32767
			fill &= (1<<blocks - 1) << blocks
			delta = 16384
		default:
			imid, iside = exactCos(angle), exactCos(16384-angle)
			delta = mul16((n-1)<<7, exactTan(iside, imid))
		}
		mid, side = float32(imid)/32768, float32(iside)/32768

		if n == 2 && stereo {
			forSide := 0
			if angle != 0 && angle != 16384 {
				forSide = 8
			}
			b.remaining -= used + forSide
			x2, y2 := x, y
			if angle > 8192 {
				x2, y2 = y, x
			}
			sign := float32(1)
			if forSide > 0 && b.raw(1) == 1 {
				sign = -1
			}
			// The side is folded even if the angle says there is none in the middle.
			mask = b.read(x2, nil, share-forSide, blocks, low, size, lowOut, level, gain, full)
			y2[0], y2[1] = -sign*x2[1], sign*x2[0]
			x0, x1 := mid*x[0], mid*x[1]
			y0, y1 := side*y[0], side*y[1]
			x[0], y[0], x[1], y[1] = x0-y0, x0+y0, x1-y1, x1+y1
		} else {
			if blocks0 > 1 && !stereo && angle&0x3fff != 0 {
				if angle > 8192 {
					delta -= delta >> (4 - size)
				} else {
					delta = min(0, delta+n<<3>>(5-size))
				}
			}
			forMid := max(0, min(share, (share-delta)/2))
			forSide := share - forMid
			b.remaining -= used
			var low2, out1 []float32
			next, shift, midGain := 0, 0, float32(1)
			if stereo {
				out1 = lowOut
			} else {
				if low != nil {
					low2 = low[n:]
				}
				next, shift, midGain = level+1, blocks0>>1, gain*mid
			}
			before := b.remaining
			if forMid >= forSide {
				mask = b.read(x, nil, forMid, blocks, low, size, out1, next, midGain, fill)
				if spare := forMid - (before - b.remaining); spare > 3<<3 && angle != 0 {
					forSide += spare - 3<<3
				}
				mask |= b.read(y, nil, forSide, blocks, low2, size, nil, next, gain*side, fill>>blocks) << shift
			} else {
				mask = b.read(y, nil, forSide, blocks, low2, size, nil, next, gain*side, fill>>blocks) << shift
				if spare := forSide - (before - b.remaining); spare > 3<<3 && angle != 16384 {
					forMid += spare - 3<<3
				}
				mask |= b.read(x, nil, forMid, blocks, low, size, out1, next, midGain, fill)
			}
		}
	} else {
		mask = b.pulses(x, share, blocks, low, cache, gain, fill)
	}

	if stereo {
		if n != 2 {
			merge(x, y, mid)
		}
		if flip {
			for i := range y {
				y[i] = -y[i]
			}
		}
	} else if level == 0 {
		if split {
			x = x[:n0]
		}
		if blocks0 > 1 {
			c.scatter(x, each0>>joined, blocks0<<joined, long)
		}
		each, blocks = each0, blocks0
		for range divided {
			blocks >>= 1
			each <<= 1
			mask |= mask >> blocks
			haar(x, blocks)
		}
		for k := range joined {
			mask = spreadOut[mask&15]
			haar(x, 1<<k)
		}
		blocks <<= joined
		if lowOut != nil {
			g := float32(math.Sqrt(float64(n0)))
			for i, v := range x {
				lowOut[i] = g * v
			}
		}
		mask &= 1<<blocks - 1
	}
	return mask
}

// pulses reads a piece that isn't split any further.
func (b *bandReader) pulses(x []float32, share, blocks int, low []float32, cache []uint8, gain float32, fill uint) uint {
	lo, hi := 0, int(cache[0])
	share--
	for range 6 {
		mid := (lo + hi + 1) >> 1
		if int(cache[mid]) >= share {
			hi = mid
		} else {
			lo = mid
		}
	}
	cost := func(q int) int {
		if q == 0 {
			return 0
		}
		return int(cache[q]) + 1
	}
	under := -1
	if lo != 0 {
		under = int(cache[lo])
	}
	q := hi
	if share-under <= int(cache[hi])-share {
		q = lo
	}
	b.remaining -= cost(q)
	for b.remaining < 0 && q > 0 {
		b.remaining += cost(q)
		q--
		b.remaining -= cost(q)
	}
	if q > 0 {
		k := q
		if q >= 8 {
			k = (8 + q&7) << (q>>3 - 1)
		}
		return b.vector(x, k, blocks, gain)
	}
	all := uint(1)<<blocks - 1
	fill &= all
	if fill == 0 {
		clear(x)
		return 0
	}
	seed := b.c.seed
	if low == nil {
		for i := range x {
			seed = seed*1664525 + 1013904223
			x[i] = float32(int32(seed) >> 20)
		}
		fill = all
	} else {
		low = low[:len(x)]
		for i := range x {
			seed = seed*1664525 + 1013904223
			if seed&0x8000 != 0 {
				x[i] = low[i] + 1.0/256
			} else {
				x[i] = low[i] - 1.0/256
			}
		}
	}
	b.c.seed = seed
	normalize(x, gain)
	return fill
}

func angleSteps(n, share, offset, cap int, stereo bool) int {
	m := 2*n - 1
	if stereo && n == 2 {
		m--
	}
	q := min(share-cap-4<<3, (share+m*offset)/m, 8<<3)
	if q < 4 {
		return 1
	}
	return (exp2Table[q&7]>>(14-q>>3) + 1) >> 1 << 1
}

func isqrt(v int) int {
	r := int(math.Sqrt(float64(v)))
	for r*r > v {
		r--
	}
	for (r+1)*(r+1) <= v {
		r++
	}
	return r
}

// merge turns a middle and a side into left and right.
func merge(x, y []float32, mid float32) {
	y = y[:len(x)]
	var xp, side float32
	for i, v := range x {
		xp += v * y[i]
		side += y[i] * y[i]
	}
	xp *= mid
	l, r := mid*mid+side-2*xp, mid*mid+side+2*xp
	if r < 6e-4 || l < 6e-4 {
		copy(y, x)
		return
	}
	gl, gr := float32(1/math.Sqrt(float64(l))), float32(1/math.Sqrt(float64(r)))
	for i, v := range x {
		m, s := mid*v, y[i]
		x[i], y[i] = gl*(m-s), gr*(m+s)
	}
}

func haar(x []float32, stride int) {
	const h = 0.70710678
	for at := 0; at+2*stride <= len(x); at += 2 * stride {
		a, b := x[at:at+stride], x[at+stride:at+2*stride]
		for i, v := range a {
			p, q := h*v, h*b[i]
			a[i], b[i] = p+q, p-q
		}
	}
}

var order = [...]int{1, 0, 3, 0, 2, 1, 7, 0, 4, 3, 6, 1, 5, 2, 15, 0, 8, 7, 12, 3, 11, 4, 14, 1, 9, 6, 13, 2, 10, 5}

// gather puts interleaved short blocks one after the other, and scatter interleaves them.
func (c *celt) gather(x []float32, n, stride int, hadamard bool) {
	var t [176]float32
	for i := range stride {
		to := i
		if hadamard {
			to = order[stride-2+i]
		}
		d := t[to*n : to*n+n]
		for j := range d {
			d[j] = x[j*stride+i]
		}
	}
	copy(x, t[:n*stride])
}

func (c *celt) scatter(x []float32, n, stride int, hadamard bool) {
	var t [176]float32
	copy(t[:], x[:n*stride])
	for i := range stride {
		from := i
		if hadamard {
			from = order[stride-2+i]
		}
		for j, v := range t[from*n : from*n+n] {
			x[j*stride+i] = v
		}
	}
}

// ways[a][b] is U(a, b) of section 4.3.4.2, how many ways pulses can fall, for the smaller
// of dimensions and pulses first: it is the same either way round.
var ways = sync.OnceValue(func() *[16][178]uint32 {
	var u [16][178]uint32
	for k := 1; k < 178; k++ {
		u[1][k] = 1
	}
	for n := 2; n < 16; n++ {
		// U(n, k) = U(n-1, k) + U(n, k-1) + U(n-1, k-1)
		for k := 1; k < 178; k++ {
			u[n][k] = u[n-1][k] + u[n][k-1] + u[n-1][k-1]
		}
	}
	return &u
})

func (b *bandReader) vector(x []float32, k, blocks int, gain float32) uint {
	u := ways()
	n := len(x)
	at := func(n, k int) uint32 {
		if n > k {
			n, k = k, n
		}
		return u[n&15][k]
	}
	i := b.uniform(at(n, k) + at(n, k+1))
	pulses := k
	each := n / blocks
	var mask uint
	var energy float32
	put := func(place, v int, negative bool) {
		if v == 0 {
			x[place] = 0
			return
		}
		mask |= 1 << (place / each)
		f := float32(v)
		energy += f * f
		if negative {
			f = -f
		}
		x[place] = f
	}
	for m := n; m > 2; m-- {
		p := at(m, k+1)
		negative := i >= p
		if negative {
			i -= p
		}
		was := k
		if k >= m {
			row := &u[m&15]
			if row[m] > i {
				k = m - 1
				for u[k&15][m] > i {
					k--
				}
			} else {
				for row[k] > i {
					k--
				}
			}
			i -= row[k]
		} else {
			for u[k&15][m] > i {
				k--
			}
			i -= u[k&15][m]
		}
		put(n-m, was-k, negative)
	}
	p := uint32(2*k + 1)
	negative := i >= p
	if negative {
		i -= p
	}
	was := k
	k = int(i+1) >> 1
	if k > 0 {
		i -= uint32(2*k - 1)
	}
	put(n-2, was-k, negative)
	put(n-1, k, i != 0)

	g := gain / float32(math.Sqrt(float64(energy)))
	for j := range x {
		x[j] *= g
	}
	rotate(x, blocks, pulses, b.spread)
	if blocks <= 1 {
		return 1
	}
	return mask
}

// rotate spreads few pulses over the band, so that they don't ring as single tones.
func rotate(x []float32, stride, k, spread int) {
	n := len(x)
	if 2*k >= n || spread == 0 {
		return
	}
	g := float64(n) / float64(n+[3]int{15, 10, 5}[spread-1]*k)
	theta := g * g / 2
	s, c := math.Sincos(math.Pi / 2 * theta)
	stride2 := 0
	if n >= 8*stride {
		stride2 = 1
		for (stride2*stride2+stride2)*stride+stride>>2 < n {
			stride2++
		}
	}
	n /= stride
	for i := range stride {
		v := x[i*n : i*n+n]
		if stride2 > 0 {
			turn(v, stride2, float32(s), float32(c))
		}
		turn(v, 1, float32(c), float32(s))
	}
}

func turn(x []float32, stride int, c, s float32) {
	n := len(x)
	for i := 0; i < n-stride; i++ {
		a, b := x[i], x[i+stride]
		x[i+stride] = c*b + s*a
		x[i] = c*a - s*b
	}
	for i := n - 2*stride - 1; i >= 0; i-- {
		a, b := x[i], x[i+stride]
		x[i+stride] = c*b + s*a
		x[i] = c*a - s*b
	}
}
