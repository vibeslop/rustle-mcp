package av1

import (
	"encoding/binary"
	"math/bits"
)

// cdfs are the odds of every symbol, which follow what is read (8.3). The constants in
// tables.go say where each symbol's begin.
type cdfs [allCdfs]uint16

// begin sets the odds a stream starts from; those of coefficients depend on the quantizer.
func (c *cdfs) begin(quant int) {
	copy(c[:], otherCdfs[:])
	i := 3
	switch {
	case quant <= 20:
		i = 0
	case quant <= 60:
		i = 1
	case quant <= 120:
		i = 2
	}
	copy(c[coefficientCdfs:], startCdfs[i][:])
}

// settle forgets how often symbols were read, so that a frame that starts from these odds
// learns quickly again.
func (c *cdfs) settle() {
	at := 0
	for _, r := range cdfRows {
		for range r[0] {
			c[at+int(r[2])] = 0
			at += int(r[1])
		}
	}
}

// coder is the arithmetic decoder of a tile (8.2).
type coder struct {
	cdfs   cdfs
	frozen bool // the odds don't change in this frame
	data   []byte
	at     int
	value  uint64 // 15 bits from bit 48 up, and what comes after them below
	valid  int    // how many bits of value are read, from bit 62 down
	span   uint32
	over   int // bytes read past the end
}

func (c *coder) start(data []byte) {
	c.data, c.at, c.value, c.valid, c.span, c.over = data, 0, 0, 0, 1<<15, 0
	c.fill()
}

// fill reads ahead. Bits are kept inverted; past the end they are zeros.
func (c *coder) fill() {
	if c.at+8 <= len(c.data) {
		// The bits that don't make a whole byte are read again next time, to the same place.
		c.value |= ^binary.BigEndian.Uint64(c.data[c.at:]) >> (1 + uint(c.valid)&63)
		n := (63 - c.valid) >> 3
		c.at += n
		c.valid += n * 8
		return
	}
	for ; c.valid <= 55; c.valid += 8 {
		b := byte(0xff)
		if c.at < len(c.data) {
			b = ^c.data[c.at]
			c.at++
		} else {
			c.over++
		}
		c.value |= uint64(b) << (55 - uint(c.valid)&63)
	}
}

// take narrows the interval to size numbers from low up.
func (c *coder) take(low, size uint32) {
	c.value -= uint64(low) << 48
	shift := bits.LeadingZeros16(uint16(size))
	c.value <<= uint(shift) & 15
	c.span = size << (uint(shift) & 15)
	if c.valid -= shift; c.valid < 15 {
		c.fill()
	}
}

// symbol reads one of n values with the odds that begin at `at`.
func (c *coder) symbol(at, n int) int {
	p := c.cdfs[at : at+n+1]
	top, scale := uint32(c.value>>48), c.span>>8
	least := uint32(4 * (n - 1))
	above, low := c.span, uint32(0)
	s := 0
	for ; s < len(p); s++ {
		if low = scale*uint32(p[s]>>6)>>1 + least; top >= low {
			break
		}
		above = low
		least -= 4
	}
	c.take(low, above-low)
	if c.frozen {
		return s
	}
	count := p[n]
	rate := 3 + count>>4 + min(uint16(bits.Len(uint(n)))-1, 2)
	if count < 32 {
		p[n]++
	}
	for i := range p[:n-1] {
		if i < s {
			p[i] += (1<<15 - p[i]) >> (rate & 15)
		} else {
			p[i] -= p[i] >> (rate & 15)
		}
	}
	return s
}

// flag is a symbol of two values.
func (c *coder) flag(at int) bool {
	p := c.cdfs[at : at+3 : at+3]
	low := c.span>>8*uint32(p[0]>>6)>>1 + 4
	one := uint32(c.value>>48) < low
	if one {
		c.take(0, low)
	} else {
		c.take(low, c.span-low)
	}
	if c.frozen {
		return one
	}
	count := p[2]
	rate := 4 + count>>4
	if count < 32 {
		p[2]++
	}
	if one {
		p[0] += (1<<15 - p[0]) >> (rate & 15)
	} else {
		p[0] -= p[0] >> (rate & 15)
	}
	return one
}

// evenly is a flag with fixed odds, p in 1<<15 for true.
func (c *coder) evenly(p uint32) bool {
	low := c.span>>8*(p>>6)>>1 + 4
	one := uint32(c.value>>48) < low
	if one {
		c.take(0, low)
	} else {
		c.take(low, c.span-low)
	}
	return one
}

// literal is an n-bit number.
func (c *coder) literal(n int) int {
	v := 0
	for range n {
		v = v<<1 | toInt(c.evenly(1<<14))
	}
	return v
}

// below is a number less than n: an NS(n).
func (c *coder) below(n int) int {
	w := floorLog2(n) + 1
	m := 1<<w - n
	v := c.literal(w - 1)
	if v < m {
		return v
	}
	return v<<1 - m + c.literal(1)
}

// subexp is subexpRef's number, coded in units of 1<<k.
func (c *coder) subexp(n, k int) int {
	for i, from := 0, 0; ; i++ {
		bits := k
		if i > 0 {
			bits += i - 1
		}
		if n <= from+3<<bits {
			return c.below(n-from) + from
		}
		if c.literal(1) == 0 {
			return c.literal(bits) + from
		}
		from += 1 << bits
	}
}
