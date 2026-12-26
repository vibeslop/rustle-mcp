package h264

import "encoding/binary"

// The inner loops work on several samples at once in 64-bit integers: eight bytes, or four
// lanes of 16 bits. That is a few times faster than one at a time, on every processor, and
// needs no assembly. The plain versions, *Go, are what they are tested against.

const (
	lanes16 = 0x0001000100010001
	bytes16 = 0x00ff00ff00ff00ff
)

func load8(b []byte, at int) uint64 { return binary.LittleEndian.Uint64(b[at:]) }

// spread is four bytes as four lanes, and pack the reverse.
func spread4(b []byte, at int) uint64 {
	v := uint64(binary.LittleEndian.Uint32(b[at:]))
	v = (v | v<<16) & 0x0000ffff0000ffff
	return (v | v<<8) & bytes16
}

func pack4(b []byte, at int, v uint64) {
	v = (v | v>>8) & 0x0000ffff0000ffff
	binary.LittleEndian.PutUint32(b[at:], uint32(v|v>>16))
}

func average(to []byte, stride int, from []byte, strideFrom, w, h int) {
	for y := range h {
		a, b := to[y*stride:][:w], from[y*strideFrom:][:w]
		if w == 4 {
			v, u := binary.LittleEndian.Uint32(a), binary.LittleEndian.Uint32(b)
			binary.LittleEndian.PutUint32(a, v|u-(v^u)>>1&0x7f7f7f7f)
			continue
		}
		if w < 4 {
			averageGo(a, w, b, w, w, 1)
			continue
		}
		for x := 0; x < w; x += 8 {
			v, u := load8(a, x), load8(b, x)
			binary.LittleEndian.PutUint64(a[x:], (v|u)-(v^u)>>1&0x7f7f7f7f7f7f7f7f)
		}
	}
}

// halve is (a - 5b + 20c + 16) / 32, held to a byte, in four lanes, for sums of two samples
// each. 2560 keeps the lanes positive until 80, a 32nd of it, comes off again.
func halve(a, b, c uint64) uint64 {
	v := (a+20*c+(16+2560)*lanes16-5*b)>>5&(0x07ff*lanes16) + (0x8000-80)*lanes16
	// The top bit is gone where v was below 80, and bit 8 up are set where above 255+80.
	above := v >> 15 & lanes16 * 0xffff
	v &= above & (0x7fff * lanes16)
	over := (v + (0x7fff-255)*lanes16) >> 15 & lanes16 * 0xff
	return (v | over) & bytes16
}

func across(to []byte, stride int, from []byte, strideFrom, w, h int) {
	for y := range h {
		row, f := to[y*stride:][:w], from[y*strideFrom:][:w+5]
		for x := 0; x < w; x += 4 {
			pack4(row, x, halve(spread4(f, x)+spread4(f, x+5), spread4(f, x+1)+spread4(f, x+4), spread4(f, x+2)+spread4(f, x+3)))
		}
	}
}

func down(to []byte, stride int, from []byte, strideFrom, w, h int) {
	for x := 0; x < w; x += 4 {
		a, b, c, d, e := spread4(from, x), spread4(from, strideFrom+x), spread4(from, 2*strideFrom+x), spread4(from, 3*strideFrom+x), spread4(from, 4*strideFrom+x)
		for y := range h {
			f := spread4(from, (y+5)*strideFrom+x)
			pack4(to, y*stride+x, halve(a+f, b+e, c+d))
			a, b, c, d, e = b, c, d, e, f
		}
	}
}

func both(to []byte, stride int, from []byte, strideFrom, w, h int, halves *[24 * 32]int16) {
	bothGo(to, stride, from, strideFrom, w, h, halves, 255)
}

func blend(to []byte, stride int, from []byte, strideFrom, w, h, fx, fy int) {
	if fx|fy == 0 {
		for y := range h {
			copy(to[y*stride:][:w], from[y*strideFrom:][:w])
		}
		return
	}
	if w < 4 {
		blendGo(to, stride, from, strideFrom, w, h, fx, fy)
		return
	}
	a, b, c, d := uint64((8-fx)*(8-fy)), uint64(fx*(8-fy)), uint64((8-fx)*fy), uint64(fx*fy)
	next := strideFrom
	if fy == 0 {
		next = 0
	}
	for x := 0; x < w; x += 4 {
		for y := range h {
			f, g := from[y*strideFrom+x:][:5], from[y*strideFrom+next+x:][:5]
			pack4(to, y*stride+x, (a*spread4(f, 0)+b*spread4(f, 1)+c*spread4(g, 0)+d*spread4(g, 1)+32*lanes16)>>6&bytes16)
		}
	}
}

func add4(to []byte, stride int, c []int16) { add4Go(to, stride, c, 255) }
func add8(to []byte, stride int, c []int16) { add8Go(to, stride, c, 255) }

// smooth filters the 16 samples along a luma edge, four for each strength; smoothChroma the 8 along
// a chroma edge.
func smooth(plane []byte, at, along, between int, alpha, beta uint8, strength *[4]uint8, limit *[3]uint8) {
	for k, s := range strength {
		if s != 0 {
			smoothLuma(plane, at+k*4*along, along, between, 4, s, int(alpha), int(beta), int(limit[min(s, 3)-1]), 255)
		}
	}
}

func smoothChroma(plane []byte, at, along, between int, alpha, beta uint8, strength *[4]uint8, limit *[3]uint8) {
	for k, s := range strength {
		if s != 0 {
			smoothHalved(plane, at+k*2*along, along, between, 2, s, int(alpha), int(beta), int(limit[min(s, 3)-1]), 255)
		}
	}
}
