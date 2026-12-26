// Package mpeg is what MPEG-1, MPEG-2 and MPEG-4 Part 2 video have in common: blocks of 8x8
// coefficients, prediction to half a sample, and frames that wait for the ones after them.
package mpeg

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

func Damaged(what string) error { return fmt.Errorf("%s: %w", what, codec.ErrDamaged) }

// Plane is one of a frame's three, or a field of one.
type Plane struct {
	Data          []byte
	Stride        int
	Width, Height int
	// Above and Below are what lies outside, when that isn't the first and last rows again.
	Above, Below []byte
}

// Field is every other row, from the first (0) or the second (1).
func (p Plane) Field(parity int) Plane {
	return Plane{Data: p.Data[parity*p.Stride:], Stride: 2 * p.Stride, Width: p.Width, Height: p.Height / 2}
}

// Row is a row of the plane, or what stands for one outside it.
func (p *Plane) Row(y int) []byte {
	switch {
	case y < 0 && p.Above != nil:
		return p.Above
	case y >= p.Height && p.Below != nil:
		return p.Below
	}
	return p.Data[min(max(y, 0), p.Height-1)*p.Stride:][:p.Width]
}

// Frame is a decoded frame, shared by the decoder and whoever was handed it.
type Frame struct {
	Planes [3]Plane
	users  atomic.Int32
	pool   *Pool
	all    []byte
	PTS    int64
	// Second is the PTS of the sample its second field came in, if that was another.
	Second     int64
	Interlaced bool
	Hidden     bool
	// Motion is what a decoder keeps with it for later frames.
	Motion any
}

// Pool makes frames, and uses released ones again.
type Pool struct {
	mu   sync.Mutex
	free []*Frame
	size [4]int
}

// Take is a frame of whole macroblocks, with one user; subX and subY are 1 where chroma is
// halved.
func (p *Pool) Take(width, height, subX, subY int) *Frame {
	p.mu.Lock()
	defer p.mu.Unlock()
	if size := [4]int{width, height, subX, subY}; size != p.size {
		p.size, p.free = size, nil
	}
	var f *Frame
	if n := len(p.free); n > 0 {
		f, p.free = p.free[n-1], p.free[:n-1]
	} else {
		cw, ch := width>>subX, height>>subY
		f = &Frame{pool: p, all: make([]byte, width*height+2*cw*ch)}
		f.Planes = [3]Plane{{Data: f.all[:width*height], Stride: width, Width: width, Height: height}, {Data: f.all[width*height:][:cw*ch], Stride: cw, Width: cw, Height: ch},
			{Data: f.all[width*height+cw*ch:], Stride: cw, Width: cw, Height: ch}}
	}
	f.users.Store(1)
	f.Interlaced, f.Hidden, f.PTS, f.Second = false, false, 0, -1
	return f
}

// Keep adds a user.
func (f *Frame) Keep() *Frame {
	if f != nil {
		f.users.Add(1)
	}
	return f
}

// Release takes one away. A nil frame has none.
func (f *Frame) Release() {
	if f == nil || f.users.Add(-1) != 0 {
		return
	}
	f.pool.mu.Lock()
	defer f.pool.mu.Unlock()
	p := &f.Planes[0]
	if f.pool.size[0] == p.Width && f.pool.size[1] == p.Height && len(f.pool.free) < 6 {
		f.pool.free = append(f.pool.free, f)
	}
}

// Fits is whether Take would give a frame of the same size.
func (f *Frame) Fits(width, height, subX, subY int) bool {
	return f.Planes[0].Width == width && f.Planes[0].Height == height && f.Planes[1].Width == width>>subX && f.Planes[1].Height == height>>subY
}

// Copy takes the samples of another frame of the same size.
func (f *Frame) Copy(from *Frame) { copy(f.all, from.all) }

// Gray fills it with one color.
func (f *Frame) Gray() {
	for i := range f.all {
		f.all[i] = 128
	}
}

// Picture is what is shown of a frame, a user of it until released. Chroma of every row
// becomes that of every other.
func (f *Frame) Picture(width, height int) *codec.Picture {
	p := &codec.Picture{Width: width, Height: height, PTS: f.PTS, Second: f.Second, Interlaced: f.Interlaced, Matrix: 2, Transfer: 2, Primaries: 2,
		Y: f.Planes[0].Data, StrideY: f.Planes[0].Stride}
	f.Keep()
	p.Release = sync.OnceFunc(f.Release)
	chroma := f.Planes[1]
	if chroma.Height*2 == f.Planes[0].Height && chroma.Width*2 == f.Planes[0].Width {
		p.U, p.V, p.StrideC = chroma.Data, f.Planes[2].Data, chroma.Stride
		return p
	}
	cw, ch := (width+1)/2, (height+1)/2
	p.U, p.V, p.StrideC = make([]byte, cw*ch), make([]byte, cw*ch), cw
	wide := f.Planes[0].Width / chroma.Width // 1 in 4:4:4
	for i, to := range [2][]byte{p.U, p.V} {
		from := f.Planes[1+i]
		for y := range ch {
			// The two rows of the same field, where there are fields.
			a, b := 2*y, 2*y+1
			if f.Interlaced {
				a, b = y/2*4+y&1, y/2*4+y&1+2
			}
			r, s := from.Data[min(a, from.Height-1)*from.Stride:][:from.Width], from.Data[min(b, from.Height-1)*from.Stride:][:from.Width]
			for x := range cw {
				k := x * 2 / wide
				j := min(k+2/wide-1, from.Width-1)
				to[y*cw+x] = byte((int(r[k]) + int(r[j]) + int(s[k]) + int(s[j]) + 2) >> 2)
			}
		}
	}
	return p
}

// Predict takes a block w by h, w a multiple of 8, from ref: (x, y) is its place there in
// half samples, which may lie outside, where the edge goes on. down rounds halves down; with
// mean the block is averaged with what is there.
func Predict(to []byte, stride int, ref *Plane, x, y, w, h int, down, mean bool) {
	halfX, halfY := x&1, y&1
	x, y = x>>1, y>>1
	from, step := ref.Data, ref.Stride
	var edge [24 * 24]byte
	if x < 0 || y < 0 || x+w+halfX > ref.Width || y+h+halfY > ref.Height {
		for r := range h + halfY {
			row := ref.Row(y + r)
			for c := range w + halfX {
				edge[r*24+c] = row[min(max(x+c, 0), ref.Width-1)]
			}
		}
		from, step, x, y = edge[:], 24, 0, 0
	}
	from = from[y*step+x:]
	const (
		low7 = 0x7f7f7f7f7f7f7f7f
		low6 = 0x3f3f3f3f3f3f3f3f
		low2 = 0x0303030303030303
		ones = 0x0101010101010101
	)
	word := binary.LittleEndian.Uint64
	half := func(a, b uint64) uint64 {
		if down {
			return a&b + (a^b)>>1&low7
		}
		return a | b - (a^b)>>1&low7
	}
	round := uint64(2 * ones)
	if down {
		round = ones
	}
	for r := range h {
		row, out := from[r*step:], to[r*stride:][:w]
		if halfX|halfY == 0 && !mean {
			copy(out, row[:w])
			continue
		}
		for c := 0; c < w; c += 8 {
			v := word(row[c:])
			switch {
			case halfX&halfY == 1:
				b, d, e := word(row[c+1:]), word(row[c+step:]), word(row[c+step+1:])
				v = (v>>2&low6 + b>>2&low6 + d>>2&low6 + e>>2&low6) + (v&low2+b&low2+d&low2+e&low2+round)>>2&low2
			case halfX == 1:
				v = half(v, word(row[c+1:]))
			case halfY == 1:
				v = half(v, word(row[c+step:]))
			}
			if mean {
				a := word(out[c:])
				v = a | v - (a^v)>>1&low7
			}
			binary.LittleEndian.PutUint64(out[c:], v)
		}
	}
}

// The transform's constants, times 8192 (Loeffler, Ligtenberg and Moschytz).
const (
	k0298 = 2446
	k0390 = 3196
	k0541 = 4433
	k0765 = 6270
	k0899 = 7373
	k1175 = 9633
	k1501 = 12299
	k1847 = 15137
	k1961 = 16069
	k2053 = 16819
	k2562 = 20995
	k3072 = 25172
)

func odd(a, b, c, d int32) (int32, int32, int32, int32) {
	z1, z2, z3, z4 := a+d, b+c, a+c, b+d
	z5 := (z3 + z4) * k1175
	z1, z2, z3, z4 = -z1*k0899, -z2*k2562, z5-z3*k1961, z5-z4*k0390
	return a*k0298 + z1 + z3, b*k2053 + z2 + z4, c*k3072 + z2 + z3, d*k1501 + z1 + z4
}

// Transform turns a block's coefficients, by row, into differences.
func Transform(c *[64]int32) {
	for y := 0; y < 64; y += 8 {
		r := c[y : y+8 : y+8]
		if r[1]|r[2]|r[3]|r[4]|r[5]|r[6]|r[7] == 0 {
			v := r[0] << 2
			r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7] = v, v, v, v, v, v, v, v
			continue
		}
		z := (r[2] + r[6]) * k0541
		t2, t3 := z-r[6]*k1847, z+r[2]*k0765
		t0, t1 := (r[0]+r[4])<<13, (r[0]-r[4])<<13
		a, d, b, e := t0+t3, t0-t3, t1+t2, t1-t2
		o0, o1, o2, o3 := odd(r[7], r[5], r[3], r[1])
		const half = 1 << 10
		r[0], r[7] = (a+o3+half)>>11, (a-o3+half)>>11
		r[1], r[6] = (b+o2+half)>>11, (b-o2+half)>>11
		r[2], r[5] = (e+o1+half)>>11, (e-o1+half)>>11
		r[3], r[4] = (d+o0+half)>>11, (d-o0+half)>>11
	}
	for x := range 8 {
		s := c[x : x+57 : x+57]
		z := (s[16] + s[48]) * k0541
		t2, t3 := z-s[48]*k1847, z+s[16]*k0765
		t0, t1 := (s[0]+s[32])<<13, (s[0]-s[32])<<13
		a, d, b, e := t0+t3, t0-t3, t1+t2, t1-t2
		o0, o1, o2, o3 := odd(s[56], s[40], s[24], s[8])
		const half = 1 << 17
		s[0], s[56] = (a+o3+half)>>18, (a-o3+half)>>18
		s[8], s[48] = (b+o2+half)>>18, (b-o2+half)>>18
		s[16], s[40] = (e+o1+half)>>18, (e-o1+half)>>18
		s[24], s[32] = (d+o0+half)>>18, (d-o0+half)>>18
	}
}

func Clamp(v int32) byte {
	if uint32(v) > 255 {
		return byte(^v >> 31)
	}
	return byte(v)
}

// Put writes a block's transform, or adds it to what is there, and clears the block.
func Put(to []byte, stride int, c *[64]int32, add bool) {
	Transform(c)
	for y := range 8 {
		row, r := to[y*stride:][:8], c[y*8:][:8]
		if add {
			for x, v := range r {
				row[x] = Clamp(int32(row[x]) + v)
			}
		} else {
			for x, v := range r {
				row[x] = Clamp(v)
			}
		}
	}
	*c = [64]int32{}
}

type word struct {
	value int16
	size  uint8
}

// Codes finds the code word the bits ahead begin with. Words are looked up by the zeros
// they begin with and the few bits behind the first one.
type Codes struct {
	words []word
	rest  int // how many bits
	zeros int // at most
}

// NewCodes makes them of words written as zeros and ones, and what each stands for.
func NewCodes(list map[string]int16) *Codes {
	c := &Codes{}
	for w := range list {
		zeros := len(w) - len(strings.TrimLeft(w, "0"))
		c.zeros, c.rest = max(c.zeros, zeros), max(c.rest, len(w)-zeros-1)
	}
	c.zeros++ // More zeros than any word has.
	c.words = make([]word, (c.zeros+1)<<c.rest)
	for w, value := range list {
		rest := strings.TrimLeft(w, "0")
		at := (len(w) - len(rest)) << c.rest
		free := c.rest
		if rest == "" {
			for i := at + 1<<c.rest; i < len(c.words); i++ {
				c.words[i] = word{value, uint8(len(w))}
			}
		}
		if rest != "" { // A word of zeros alone takes whatever follows.
			free -= len(rest) - 1
			for i, b := range rest[1:] {
				at |= int(b-'0') << (c.rest - 1 - i)
			}
		}
		for i := range 1 << free {
			c.words[at+i] = word{value, uint8(len(w))}
		}
	}
	return c
}

// Next is the value of the word ahead; ok is false when there is none.
func (c *Codes) Next(r *bitstream.Reader) (value int, ok bool) {
	ahead := r.Peek()
	zeros := min(bits.LeadingZeros32(ahead), c.zeros)
	w := c.words[zeros<<c.rest|int(ahead<<(zeros+1)>>(32-c.rest))]
	r.At += int(w.size)
	return int(w.value), w.size != 0
}
