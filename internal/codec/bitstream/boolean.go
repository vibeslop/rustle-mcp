package bitstream

import (
	"encoding/binary"
	"math/bits"
)

// Boolean decodes the compressed parts of VP8 and VP9 video, one decision at a time.
type Boolean struct {
	data []byte
	// value holds the bits being decided on at its top, and more below for later; ready is
	// how many are left besides the eight the next decision looks at.
	value uint64
	ready int
	span  uint32
}

func (b *Boolean) Start(data []byte) { *b = Boolean{data: data, ready: -8, span: 255} }

// fill takes in as many bytes as there is room for. Zeros follow the last.
func (b *Boolean) fill() {
	room := 48 - b.ready
	if len(b.data) >= 8 {
		n := room&^7 + 8
		b.value |= binary.BigEndian.Uint64(b.data) >> (64 - n) << (room & 7)
		b.data = b.data[n>>3:]
		b.ready += n
		return
	}
	for room >= 0 {
		if len(b.data) == 0 {
			b.ready += 1 << 30
			return
		}
		b.value |= uint64(b.data[0]) << room
		b.data = b.data[1:]
		b.ready += 8
		room -= 8
	}
}

// Read decides between 0, whose probability is p in 256, and 1.
func (b *Boolean) Read(p uint8) int {
	if b.ready < 0 {
		b.fill()
	}
	split := 1 + (b.span-1)*uint32(p)>>8
	high := uint64(split) << 56
	bit := 0
	if b.value >= high {
		b.value -= high
		split = b.span - split
		bit = 1
	}
	down := bits.LeadingZeros8(uint8(split))
	b.span = split << down
	b.value <<= down
	b.ready -= down
	return bit
}

// Bits reads n even decisions as a number.
func (b *Boolean) Bits(n int) int {
	v := 0
	for range n {
		v = v<<1 | b.Read(128)
	}
	return v
}

// Tree follows a tree of decisions to a value: each pair in it is where to go next for a zero
// and for a one, or if not above zero, the value with its sign changed.
func (b *Boolean) Tree(t []int8, p []uint8) int {
	n := 0
	for {
		n = int(t[n+b.Read(p[n>>1])])
		if n <= 0 {
			return -n
		}
	}
}
