package codec

import (
	"encoding/binary"
	"sync"
)

// Deep is a frame as the newer formats decode it: samples of 16 bits whatever their depth,
// in any chroma layout.
type Deep struct {
	// Planes start at the first sample shown. The chroma planes are empty in gray video.
	Planes        [3][]uint16
	Strides       [3]int
	Width, Height int
	// SubX and SubY are 1 where chroma has half the samples in that direction.
	SubX, SubY int
	Depth      [3]int
	// Lined is whether odd rows are of another moment than even ones, not to be mixed.
	Lined bool
}

// Buffers keeps the planes of released pictures for later ones.
type Buffers struct {
	mu   sync.Mutex // callers release from anywhere
	free [][]byte
}

// Picture makes a picture of a frame in 8 bits, with whole chroma if the frame has that and in
// 4:2:0 otherwise. The caller sets its time and colors.
func (b *Buffers) Picture(f *Deep) *Picture {
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	whole := f.SubX|f.SubY == 0 && len(f.Planes[1]) > 0
	if whole {
		cw, ch = w, h
	}
	size := w*h + 2*cw*ch
	b.mu.Lock()
	var all []byte
	for n := len(b.free); n > 0 && all == nil; n = len(b.free) {
		if len(b.free[n-1]) == size {
			all = b.free[n-1]
		}
		b.free = b.free[:n-1] // one of another size is of no more use
	}
	b.mu.Unlock()
	if all == nil {
		all = make([]byte, size)
	}
	out := &Picture{
		Y: all[:w*h], U: all[w*h:][:cw*ch], V: all[w*h+cw*ch:],
		StrideY: w, StrideC: cw, Width: w, Height: h, Whole: whole,
		Release: sync.OnceFunc(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.free) < 4 {
				b.free = append(b.free, all)
			}
		}),
	}
	narrow(out.Y, w, f.Planes[0], f.Strides[0], w, h, f.Depth[0]-8)
	for plane, to := range [2][]byte{out.U, out.V} {
		plane++
		from, stride := f.Planes[plane], f.Strides[plane]
		if len(from) == 0 {
			for i := range to {
				to[i] = 128
			}
			continue
		}
		if whole || f.SubX == 1 && f.SubY == 1 {
			narrow(to, cw, from, stride, cw, ch, f.Depth[plane]-8)
			continue
		}
		// Each sample is the mean of the two or four it replaces.
		planeW, planeH := (w+f.SubX)>>f.SubX, (h+f.SubY)>>f.SubY
		stepX, stepY := 2>>f.SubX, 2>>f.SubY
		down := f.Depth[plane] - 8 + 2
		for y := range ch {
			first, second := y*stepY, y*stepY+stepY-1
			if f.Lined && stepY == 2 {
				first = y>>1*4 + y&1
				second = first + 2
			}
			a, b := from[min(first, planeH-1)*stride:], from[min(second, planeH-1)*stride:]
			for x := range cw {
				i, k := min(x*stepX, planeW-1), min(x*stepX+stepX-1, planeW-1)
				v := uint32(a[i]) + uint32(a[k]) + uint32(b[i]) + uint32(b[k])
				to[y*cw+x] = uint8(min((v+1<<(down-1))>>down, 255))
			}
		}
	}
	return out
}

// narrow takes samples to 8 bits, down fewer than they have. It does eight at a time, in
// lanes of 16 bits.
func narrow(to []byte, toStride int, from []uint16, stride, w, h, down int) {
	const lanes = 0x0001000100010001
	round := uint16(1) << down >> 1
	rounds, mask := uint64(round)*lanes, uint64(0xffff>>down)*lanes
	four := func(f []uint16) uint64 {
		v := uint64(f[0]) | uint64(f[1])<<16 | uint64(f[2])<<32 | uint64(f[3])<<48
		v = (v + rounds) >> down & mask
		v -= v >> 8 & lanes // rounded up to 256
		v = (v | v>>8) & 0x0000ffff0000ffff
		return (v | v>>16) & 0xffffffff
	}
	for y := range h {
		row, f := to[y*toStride:][:w], from[y*stride:][:w]
		for len(f) >= 8 && len(row) >= 8 {
			binary.LittleEndian.PutUint64(row, four(f[:4])|four(f[4:8])<<32)
			row, f = row[8:], f[8:]
		}
		for i, v := range f {
			row[i] = uint8(min((v+round)>>down, 255))
		}
	}
}
