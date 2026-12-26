// Package flac decodes FLAC (RFC 9639).
package flac

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

type decoder struct {
	rate, channels, depth int
	out                   [][]float32
	samples               [8][]int64
	last                  int
}

// New makes a decoder from a STREAMINFO block.
func New(config []byte) (codec.Audio, error) {
	// Matroska and Ogg keep the file's first bytes in front of it.
	for i := 0; i+8 < len(config) && i < 32; i++ {
		if string(config[i:i+4]) == "fLaC" {
			config = config[i+8:]
			break
		}
	}
	if len(config) < 18 {
		return nil, fmt.Errorf("STREAMINFO: %w", codec.ErrDamaged)
	}
	v := binary.BigEndian.Uint64(config[10:])
	d := &decoder{rate: int(v >> 44), channels: int(v>>41&7) + 1, depth: int(v>>36&31) + 1}
	d.out = make([][]float32, d.channels)
	if d.rate == 0 {
		return nil, fmt.Errorf("STREAMINFO: %w", codec.ErrDamaged)
	}
	return d, nil
}

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }
func (d *decoder) Reset()        {}

// reader reads bits from the top down. Past the end it reads zeros, and says so.
type reader struct {
	data []byte
	at   int
}

func (r *reader) peek() uint64 {
	i := r.at >> 3
	if i+8 <= len(r.data) {
		return binary.BigEndian.Uint64(r.data[i:]) << (r.at & 7)
	}
	v := uint64(0)
	for k := range 8 {
		v <<= 8
		if i+k < len(r.data) {
			v |= uint64(r.data[i+k])
		}
	}
	return v << (r.at & 7)
}

// u reads up to 32 bits, and s as many with a sign.
func (r *reader) u(n int) uint32 {
	if n == 0 {
		return 0
	}
	v := r.peek() >> (64 - n)
	r.at += n
	return uint32(v)
}

func (r *reader) s(n int) int64 {
	if n == 0 {
		return 0
	}
	if n > 32 { // The side channel of 32-bit sound has 33.
		high := r.s(n - 32)
		return high<<32 | int64(r.u(32))
	}
	v := int64(r.peek()) >> (64 - n)
	r.at += n
	return v
}

// unary counts zeros up to a one.
func (r *reader) unary() int {
	n := 0
	for {
		v := r.peek()
		z := bits.LeadingZeros64(v)
		if have := 64 - r.at&7; z < have {
			r.at += z + 1
			return n + z
		} else {
			n += have
			r.at += have
		}
		if r.over() {
			return n
		}
	}
}

func (r *reader) over() bool { return r.at > len(r.data)*8 }

func (d *decoder) Decode(packet []byte) ([][]float32, error) {
	count, err := d.frame(packet)
	if err != nil {
		count = d.last
		for c := range d.out {
			d.out[c] = make([]float32, count)
		}
		return d.out, err
	}
	d.last = count
	return d.out, nil
}

func (d *decoder) frame(packet []byte) (int, error) {
	damaged := fmt.Errorf("a FLAC frame: %w", codec.ErrDamaged)
	r := &reader{data: packet}
	if r.u(15) != 0x7ffc {
		return 0, damaged
	}
	r.u(1)
	size, rate, layout, depthCode := r.u(4), r.u(4), r.u(4), r.u(3)
	r.u(1)
	// The frame's number is written like UTF-8.
	first := byte(r.u(8))
	if n := bits.LeadingZeros8(^first); n > 1 {
		r.at += 8 * (n - 1)
	}
	count := 0
	switch {
	case size == 1:
		count = 192
	case size >= 2 && size <= 5:
		count = 576 << (size - 2)
	case size == 6:
		count = int(r.u(8)) + 1
	case size == 7:
		count = int(r.u(16)) + 1
	case size >= 8:
		count = 256 << (size - 8)
	default:
		return 0, damaged
	}
	switch rate {
	case 12:
		r.u(8)
	case 13, 14:
		r.u(16)
	}
	r.u(8)
	depth := [8]int{d.depth, 8, 12, 0, 16, 20, 24, 32}[depthCode]
	channels := int(layout) + 1
	if layout > 7 {
		channels = 2
	}
	if channels != d.channels || layout > 10 || depth == 0 {
		return 0, damaged
	}
	for c := range channels {
		if cap(d.samples[c]) < count {
			d.samples[c] = make([]int64, count)
		}
		d.samples[c] = d.samples[c][:count]
		wide := depth
		// The channel that holds a difference needs one more bit.
		if (layout == 8 && c == 1) || (layout == 9 && c == 0) || (layout == 10 && c == 1) {
			wide++
		}
		if !subframe(r, d.samples[c], wide) {
			return 0, damaged
		}
	}
	a, b := d.samples[0], d.samples[1]
	switch layout {
	case 8:
		for i := range a {
			b[i] = a[i] - b[i]
		}
	case 9:
		for i := range a {
			a[i] += b[i]
		}
	case 10:
		for i := range a {
			mid, side := a[i]<<1|b[i]&1, b[i]
			a[i], b[i] = (mid+side)>>1, (mid-side)>>1
		}
	}
	scale := 1 / float32(int64(1)<<(depth-1))
	for c := range d.out {
		if cap(d.out[c]) < count {
			d.out[c] = make([]float32, count)
		}
		out := d.out[c][:count]
		for i, v := range d.samples[c] {
			out[i] = float32(v) * scale
		}
		d.out[c] = out
	}
	return count, nil
}

var fixed = [5][]int64{{}, {1}, {2, -1}, {3, -3, 1}, {4, -6, 4, -1}}

func subframe(r *reader, out []int64, depth int) bool {
	r.u(1)
	kind := r.u(6)
	wasted := 0
	if r.u(1) == 1 {
		wasted = r.unary() + 1
		depth -= wasted
		if depth <= 0 {
			return false
		}
	}
	switch {
	case kind == 0:
		v := r.s(depth)
		for i := range out {
			out[i] = v
		}
	case kind == 1:
		for i := range out {
			out[i] = r.s(depth)
		}
	case kind >= 8 && kind <= 12, kind >= 32:
		order := int(kind) - 8
		if kind >= 32 {
			order = int(kind) - 31
		}
		if order > len(out) {
			return false
		}
		for i := range order {
			out[i] = r.s(depth)
		}
		weights, shift := fixed[min(order, 4)], 0
		if kind >= 32 {
			precision := int(r.u(4)) + 1
			shift = int(r.s(5))
			if precision == 16 || shift < 0 {
				return false
			}
			weights = make([]int64, order)
			for i := range weights {
				weights[i] = r.s(precision)
			}
		}
		if !residual(r, out, order) {
			return false
		}
		predict(out, weights, shift)
	default:
		return false
	}
	if wasted > 0 {
		for i := range out {
			out[i] <<= wasted
		}
	}
	return !r.over()
}

func predict(out, weights []int64, shift int) {
	order := len(weights)
	for i := order; i < len(out); i++ {
		sum := int64(0)
		past := out[i-order : i]
		for k, w := range weights {
			sum += w * past[order-1-k]
		}
		out[i] += sum >> shift
	}
}

// residual reads what the prediction missed, in partitions that each have their Rice code.
func residual(r *reader, out []int64, order int) bool {
	method, parts := r.u(2), 1<<r.u(4)
	if method > 1 || len(out)%parts != 0 || len(out)/parts < order {
		return false
	}
	wide := 4 + int(method)
	size := len(out) / parts
	for p := range parts {
		from, to := p*size, (p+1)*size
		if p == 0 {
			from = order
		}
		k := int(r.u(wide))
		if k == 1<<wide-1 {
			n := int(r.u(5))
			for i := from; i < to; i++ {
				out[i] = r.s(n)
			}
			continue
		}
		for i := from; i < to; i++ {
			// Most codes are whole in one look.
			w := r.peek()
			z := bits.LeadingZeros64(w)
			var v uint64
			if z+1+k <= 56 {
				v = uint64(z)<<k | w<<(z+1)>>(64-k)
				if k == 0 {
					v = uint64(z)
				}
				r.at += z + 1 + k
			} else {
				q := uint64(r.unary())
				v = q<<k | uint64(r.u(k))
			}
			out[i] = int64(v>>1) ^ -int64(v&1)
		}
		if r.over() {
			return false
		}
	}
	return true
}
