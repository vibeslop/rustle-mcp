// Package prores decodes Apple ProRes video, which cameras and editors write, from SMPTE RDD 36.
package prores

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"sync"
	"sync/atomic"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

func damaged(what string) error { return mpeg.Damaged("ProRes " + what) }

// decoder implements codec.Video. Every frame stands alone, and so does each slice in it.
type decoder struct {
	threads int
	buffers codec.Buffers
	planes  [3][]uint16
	strides [3]int
}

// New makes a decoder. Frames say all there is to know about them.
func New([]byte) (codec.Video, error) { return &decoder{threads: 1}, nil }

// Threads implements codec.Threaded.
func (d *decoder) Threads(n int) { d.threads = max(1, n) }

func (d *decoder) Flush() []*codec.Picture { return nil }

// frame is what a frame's header says.
type frame struct {
	width, height int
	whole         bool // 4:4:4
	alpha         bool
	mode          int // 0 for a progressive frame, 1 for one whose top field comes first, 2 for the other
	weights       [2][64]int32
	scan          *[64]uint8
}

func (d *decoder) Decode(sample []byte, pts int64, skip bool) (_ []*codec.Picture, err error) {
	defer codec.Rescue(&err)
	if skip {
		return nil, nil
	}
	h := sample
	if len(h) > 8 && string(h[4:8]) == "icpf" { // Matroska leaves this out
		h = h[8:]
	}
	if len(h) < 20 {
		return nil, damaged("frame")
	}
	size := int(binary.BigEndian.Uint16(h))
	if size < 20 || size > len(h) {
		return nil, damaged("frame header")
	}
	if version := h[3]; version > 1 {
		return nil, fmt.Errorf("ProRes version %d: %w", version, codec.ErrUnsupported)
	}
	f := &frame{width: int(binary.BigEndian.Uint16(h[8:])), height: int(binary.BigEndian.Uint16(h[10:])),
		whole: h[12]>>6 == 3, mode: int(h[12] >> 2 & 3), alpha: h[17]&15 != 0, scan: &progressive}
	// Each 8 macroblocks have a size of 2 bytes at least.
	if f.width == 0 || f.height == 0 || h[12]>>6 < 2 || f.mode == 3 || (f.width+15)/16*((f.height+15)/16)/4 > len(sample) {
		return nil, damaged("frame header")
	}
	if f.mode != 0 {
		f.scan = &interlaced
	}
	rest := h[20:size]
	for i := range f.weights {
		if h[19]>>(1-i)&1 != 0 && len(rest) >= 64 {
			for k, v := range rest[:64] {
				f.weights[i][k] = int32(v)
			}
			rest = rest[64:]
		} else if i == 1 {
			f.weights[1] = f.weights[0]
		} else {
			for k := range f.weights[0] {
				f.weights[0][k] = 4
			}
		}
	}
	d.room(f)
	data := h[size:]
	for field := range 1 + min(f.mode, 1) {
		start, step, height := 0, 1, f.height
		if f.mode != 0 {
			start, step = field^(f.mode-1), 2
			height = (f.height + 1 - start) / 2
		}
		n, e := d.picture(f, data, start, step, height)
		if err == nil {
			err = e
		}
		if n == 0 {
			break
		}
		data = data[n:]
	}
	out := d.buffers.Picture(&codec.Deep{Planes: d.planes, Strides: d.strides, Width: f.width, Height: f.height,
		SubX: 1 - min(1, d.strides[1]/d.strides[0]), Depth: [3]int{10, 10, 10}, Lined: f.mode != 0})
	out.PTS, out.Interlaced = pts, f.mode != 0
	known := func(code byte) int {
		if code == 0 {
			return 2
		}
		return int(code)
	}
	out.Primaries, out.Transfer, out.Matrix = known(h[14]), known(h[15]), known(h[16])
	return []*codec.Picture{out}, err
}

// room sees that the planes hold a frame, in whole macroblocks of either field.
func (d *decoder) room(f *frame) {
	wide, high := (f.width+15)&^15, (f.height+31)&^31
	half := wide / 2
	if f.whole {
		half = wide
	}
	d.strides = [3]int{wide, half, half}
	for i, stride := range d.strides {
		if len(d.planes[i]) != stride*high {
			d.planes[i] = make([]uint16, stride*high)
		}
	}
}

// slice is a part of a row of macroblocks.
type slice struct {
	data  []byte
	x, y  int // of its first macroblock
	count int // of macroblocks
}

// picture decodes a frame or a field, whose rows are step apart from start. It returns how long
// the picture's data is, 0 if that can't be told.
func (d *decoder) picture(f *frame, data []byte, start, step, height int) (int, error) {
	if len(data) < 8 {
		return 0, damaged("picture")
	}
	header, size := int(data[0]>>3), int(binary.BigEndian.Uint32(data[1:]))
	largest := 1 << (data[7] >> 4 & 3)
	if header < 8 || size < header || size > len(data) {
		return 0, damaged("picture header")
	}
	var slices []slice
	wide, high := (f.width+15)/16, (height+15)/16
	for y := range high {
		for x, count := 0, largest; x < wide; {
			for x+count > wide {
				count /= 2
			}
			slices = append(slices, slice{x: x, y: y, count: count})
			x += count
		}
	}
	table, at := data[header:size], 2*len(slices)
	if at > len(table) {
		return size, damaged("slice table")
	}
	for i := range slices {
		n := int(binary.BigEndian.Uint16(table[2*i:]))
		if at+n > len(table) {
			slices = slices[:i]
			break
		}
		slices[i].data = table[at : at+n]
		at += n
	}
	var next, bad atomic.Int32
	work := func() (err error) {
		defer codec.Rescue(&err)
		var b blocks
		for {
			i := int(next.Add(1)) - 1
			if i >= len(slices) {
				return nil
			}
			if !b.slice(d, f, &slices[i], start, step) {
				bad.Add(1)
			}
		}
	}
	var wait sync.WaitGroup
	for range min(d.threads, len(slices)) - 1 {
		wait.Go(func() {
			if work() != nil {
				bad.Add(1)
			}
		})
	}
	err := work()
	wait.Wait()
	if err == nil && bad.Load() > 0 {
		err = damaged("slice")
	}
	return size, err
}

// blocks are the coefficients of a slice's macroblocks, at most 8 of 4 blocks.
type blocks [32][64]int32

func (b *blocks) slice(d *decoder, f *frame, s *slice, start, step int) bool {
	data := s.data
	if len(data) < 6 {
		return false
	}
	header, scale := int(data[0]>>3), int32(data[1])
	if scale > 128 {
		scale = 128 + 4*(scale-128)
	}
	sizes := [3]int{int(binary.BigEndian.Uint16(data[2:])), int(binary.BigEndian.Uint16(data[4:]))}
	sizes[2] = len(data) - header - sizes[0] - sizes[1]
	if f.alpha && len(data) >= 8 {
		sizes[2] = int(binary.BigEndian.Uint16(data[6:]))
	}
	if header < 6 || sizes[2] < 0 || header+sizes[0]+sizes[1]+sizes[2] > len(data) {
		return false
	}
	data = data[header:]
	good := true
	for plane, size := range sizes {
		each, wide := 4, 16 // blocks in a macroblock, and its width
		if plane > 0 && !f.whole {
			each, wide = 2, 8
		}
		count := s.count * each
		if !b.read(data[:size], count, f.scan, &f.weights[min(plane, 1)], scale) {
			good = false
		}
		data = data[size:]
		stride := d.strides[plane]
		to := d.planes[plane][(s.y*16*step+start)*stride+s.x*wide:]
		for i := range count {
			x, y := i&1, i>>1&1
			if each == 2 {
				x, y = 0, i&1
			} else if plane > 0 {
				x, y = y, x
			}
			put(to[y*8*step*stride+i/each*wide+x*8:], stride*step, &b[i])
		}
	}
	return good
}

// put writes a block's transform, whose coefficients are four times theirs, as samples of 10
// bits, and clears it.
func put(to []uint16, stride int, c *[64]int32) {
	mpeg.Transform(c)
	for y := range 8 {
		row, r := to[y*stride:][:8], c[y*8:][:8]
		for x, v := range r {
			row[x] = uint16(min(max((v+1025)>>1, 0), 1023))
		}
	}
	*c = [64]int32{}
}

// book is a code of small numbers in Rice's way and larger ones in Golomb's: the most zeros
// ahead that the first has, and the bits after them in either.
type book struct{ most, rice, golomb uint8 }

// golomb is Golomb's code alone.
func golomb(order uint8) book { return book{0, order, order + 1} }

// The books by the number before the one to read (tables 9 to 11). The last goes on.
var (
	steps  = [4]book{golomb(0), golomb(1), {1, 2, 3}, golomb(3)}
	runs   = [16]book{{2, 0, 1}, {2, 0, 1}, {1, 0, 1}, {1, 0, 1}, golomb(0), {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, golomb(1), golomb(1), golomb(1), golomb(1), golomb(1), golomb(1), golomb(2)}
	levels = [9]book{{2, 0, 2}, {1, 0, 1}, {2, 0, 1}, golomb(0), golomb(1), golomb(1), golomb(1), golomb(1), golomb(2)}
)

// number reads one, or returns -1 when there is none.
func number(r *bitstream.Reader, b book) int32 {
	ahead := r.Peek()
	zeros := bits.LeadingZeros32(ahead)
	if zeros <= int(b.most) {
		size := zeros + 1 + int(b.rice)
		r.At += size
		return int32(zeros)<<b.rice | int32(ahead>>(32-size))&(1<<b.rice-1)
	}
	first := int(b.most) + 1
	zeros -= first
	if zeros > 20 {
		return -1
	}
	size := zeros + int(b.golomb) + 1
	r.At += first + zeros
	return int32(r.U(size)) - 1<<b.golomb + int32(first)<<b.rice
}

// signed is the number that stands for one of either sign.
func signed(v int32) int32 { return v>>1 ^ -(v & 1) }

// read reads count blocks: the first coefficient of all, then the second of all, and so on.
func (b *blocks) read(data []byte, count int, scan *[64]uint8, weights *[64]int32, scale int32) bool {
	r := bitstream.Reader{Data: data}
	var by [64]int32
	for i, at := range scan {
		by[i] = weights[at] * scale
	}
	// That is eight times what one is worth; put wants four.
	worth := func(v, by int32) int32 { return (v*by + 1) >> 1 }
	v := number(&r, golomb(5))
	if v < 0 {
		return false
	}
	level, change := signed(v), int32(3)
	b[0][0] = worth(level, by[0])
	for i := 1; i < count; i++ {
		if v = number(&r, steps[min(max(change, -change), 3)]); v < 0 {
			return false
		}
		if v = signed(v); change < 0 {
			v = -v
		}
		change = v
		level += v
		b[i][0] = worth(level, by[0])
	}
	run, size, shift := int32(4), int32(1), bits.TrailingZeros(uint(count))
	for at := count - 1; ; {
		if left := len(data)*8 - r.At; left <= 0 || left < 32 && r.Peek() == 0 {
			return true // what is left is stuffing
		}
		if run = number(&r, runs[min(run, 15)]); run < 0 {
			return false
		}
		if at += int(run) + 1; at >= count*64 {
			return false
		}
		if size = number(&r, levels[min(size, 8)]); size < 0 {
			return false
		}
		v := size + 1
		if r.U(1) != 0 {
			v = -v
		}
		i := at >> shift & 63
		b[at&(count-1)][scan[i]] = worth(v, by[i])
	}
}

// The order coefficients come in, as places in a block by row (figures 4 and 5).
var (
	progressive = order([64]uint8{
		0, 1, 4, 5, 16, 17, 21, 22, 2, 3, 6, 7, 18, 20, 23, 28, 8, 9, 12, 13, 19, 24, 27, 29, 10, 11, 14, 15, 25, 26, 30, 31,
		32, 33, 37, 38, 45, 46, 53, 54, 34, 36, 39, 44, 47, 52, 55, 60, 35, 40, 43, 48, 51, 56, 59, 61, 41, 42, 49, 50, 57, 58, 62, 63})
	interlaced = order([64]uint8{
		0, 2, 8, 10, 32, 34, 35, 41, 1, 3, 9, 11, 33, 36, 40, 42, 4, 6, 12, 14, 37, 39, 43, 49, 5, 7, 13, 15, 38, 44, 48, 50,
		16, 18, 19, 25, 45, 47, 51, 57, 17, 20, 24, 26, 46, 52, 56, 58, 21, 23, 27, 30, 53, 55, 59, 62, 22, 28, 29, 31, 54, 60, 61, 63})
)

func order(places [64]uint8) (scan [64]uint8) {
	for at, i := range places {
		scan[i] = uint8(at)
	}
	return scan
}
