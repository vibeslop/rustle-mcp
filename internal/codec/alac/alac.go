// Package alac decodes Apple Lossless, as its reference decoder describes it.
package alac

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

type decoder struct {
	rate, channels, depth int
	length                int // samples of a full packet
	// How the lengths of the numbers adapt: the first mean, its speed, and the longest.
	mean, speed, most uint32
	samples           [2][]int32
	low               []uint16 // the bits kept apart because they are noise
	pcm               [8][]float32
	last              int
}

// New makes a decoder from an ALACSpecificConfig.
func New(config []byte) (codec.Audio, error) {
	// Older files keep it inside the boxes it was found in.
	for len(config) >= 36 && (string(config[4:8]) == "frma" || string(config[4:8]) == "alac") {
		config = config[12:]
	}
	if len(config) < 24 {
		return nil, fmt.Errorf("an Apple Lossless header: %w", codec.ErrDamaged)
	}
	d := &decoder{
		length: int(binary.BigEndian.Uint32(config)), depth: int(config[5]),
		speed: uint32(config[6]), mean: uint32(config[7]), most: uint32(config[8]),
		channels: int(config[9]), rate: int(binary.BigEndian.Uint32(config[20:])),
	}
	if d.length <= 0 || d.length > 1<<16 || d.channels < 1 || d.channels > 8 || d.rate <= 0 || d.most > 20 {
		return nil, fmt.Errorf("an Apple Lossless header: %w", codec.ErrDamaged)
	}
	switch d.depth {
	case 16, 20, 24, 32:
	default:
		return nil, fmt.Errorf("Apple Lossless of %d bits: %w", d.depth, codec.ErrUnsupported)
	}
	d.last = d.length
	return d, nil
}

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }
func (d *decoder) Reset()        {}

func (d *decoder) Decode(packet []byte) (out [][]float32, err error) {
	defer func() {
		// Every channel is as long as the longest, whatever was missing.
		n := 0
		for c := range d.channels {
			n = max(n, len(d.pcm[c]))
		}
		if n == 0 {
			n = d.last
		}
		d.last = n
		for c := range d.channels {
			if missing := n - len(d.pcm[c]); missing > 0 {
				d.pcm[c] = append(d.pcm[c], make([]float32, missing)...)
			}
		}
		out = d.pcm[:d.channels]
	}()
	defer codec.Rescue(&err)
	for c := range d.pcm {
		d.pcm[c] = d.pcm[c][:0]
	}
	damaged := fmt.Errorf("Apple Lossless: %w", codec.ErrDamaged)
	r := &bitstream.Reader{Data: packet}
	for c := 0; ; {
		if r.Over() {
			return nil, damaged
		}
		switch kind := r.U(3); kind {
		case 0, 1, 3: // one channel, two, or the bass
			n := 1
			if kind == 1 {
				n = 2
			}
			if c+n > d.channels {
				return nil, damaged
			}
			if err := d.element(r, c, n); err != nil {
				return nil, err
			}
			c += n
		case 4: // bytes for others
			r.U(4)
			align := r.Flag()
			n := int(r.U(8))
			if n == 255 {
				n += int(r.U(8))
			}
			if align {
				r.At = (r.At + 7) &^ 7
			}
			r.At += 8 * n
		case 6: // padding
			n := int(r.U(4))
			if n == 15 {
				n += int(r.U(8)) - 1
			}
			r.At += 8 * n
		case 7:
			return nil, nil
		default:
			return nil, damaged
		}
	}
}

// element decodes n channels, the first of them c.
func (d *decoder) element(r *bitstream.Reader, c, n int) error {
	damaged := fmt.Errorf("Apple Lossless: %w", codec.ErrDamaged)
	r.U(16)
	partial, apart, plain := r.Flag(), int(r.U(2))*8, r.Flag()
	count := d.length
	if partial {
		count = int(r.U(32))
	}
	if count <= 0 || count > d.length || apart > 16 || apart >= d.depth {
		return damaged
	}
	for i := range n {
		if cap(d.samples[i]) < count {
			d.samples[i] = make([]int32, d.length)
		}
		d.samples[i] = d.samples[i][:count]
	}
	mixBits, mix := uint32(0), int32(0)
	if plain {
		apart = 0
		for k := range count {
			for i := range n {
				d.samples[i][k] = int32(r.U(d.depth)) << (32 - d.depth) >> (32 - d.depth)
			}
		}
	} else {
		width := d.depth - apart + n - 1
		if width > 32 {
			return damaged
		}
		mixBits, mix = r.U(8), int32(int8(r.U(8)))
		var predictors [2]predictor
		for i := range n {
			p := &predictors[i]
			p.twice = r.U(4) != 0
			p.shift = r.U(4)
			p.speed = r.U(3)
			p.n = int(r.U(5))
			for k := range p.n {
				p.weights[k] = int16(r.U(16))
			}
		}
		from := r.At
		r.At += apart * count * n
		for i := range n {
			x := d.samples[i]
			if err := d.numbers(r, x, d.speed*predictors[i].speed/4, width); err != nil {
				return err
			}
			if predictors[i].twice {
				first := predictor{n: 31}
				first.undo(x, width)
			}
			predictors[i].undo(x, width)
		}
		if apart > 0 {
			to := r.At
			r.At = from
			d.low = d.low[:0]
			for range count * n {
				d.low = append(d.low, uint16(r.U(apart)))
			}
			r.At = to
		}
	}
	if r.Over() {
		return damaged
	}
	if n == 2 && mix != 0 {
		u, v := d.samples[0], d.samples[1]
		for k := range u {
			left := u[k] + v[k] - mix*v[k]>>(mixBits&31)
			u[k], v[k] = left, left-v[k]
		}
	}
	scale := 1 / float32(uint32(1)<<(d.depth-1))
	for i := range n {
		out := d.pcm[c+i]
		for k, v := range d.samples[i] {
			if apart > 0 {
				v = v<<apart | int32(d.low[k*n+i])
			}
			out = append(out, float32(v)*scale)
		}
		d.pcm[c+i] = out
	}
	return nil
}

// numbers reads what the predictor missed by. Each number is a count of ones and some bits,
// as many as the last numbers were large; runs of zeros are one number.
func (d *decoder) numbers(r *bitstream.Reader, out []int32, speed uint32, width int) error {
	mean, odd := d.mean, uint32(0)
	for at := 0; at < len(out); {
		k := min(uint32(31-bits.LeadingZeros32(mean>>9+3)), d.most)
		n := number(r, 1<<k-1, int(k), width) + odd
		out[at] = int32((n+1)>>1) * (int32(n&1)*-2 + 1)
		at++
		mean += speed*n - speed*mean>>9
		if n-odd > 0xffff {
			mean = 0xffff
		}
		if odd = 0; mean<<2 < 512 && at < len(out) {
			k := bits.LeadingZeros32(mean) - 24 + int((mean+16)>>6)
			zeros := int(number(r, (1<<k-1)&(1<<d.most-1), k, 16))
			if zeros > len(out)-at {
				return fmt.Errorf("Apple Lossless: %w", codec.ErrDamaged)
			}
			clear(out[at : at+zeros])
			at += zeros
			// The number after a run isn't zero, and is written one less.
			if zeros < 0xffff {
				odd = 1
			}
			mean = 0
		}
		if r.Over() {
			return fmt.Errorf("Apple Lossless: %w", codec.ErrDamaged)
		}
	}
	return nil
}

func number(r *bitstream.Reader, times uint32, k, width int) uint32 {
	next := r.Peek()
	ones := bits.LeadingZeros32(^next)
	if ones >= 9 {
		r.At += 9
		return r.U(width)
	}
	v := next << (ones + 1) >> (32 - k)
	if v < 2 {
		r.At += ones + k
		return uint32(ones) * times
	}
	r.At += ones + 1 + k
	return uint32(ones)*times + v - 1
}

type predictor struct {
	twice        bool
	shift, speed uint32
	n            int
	weights      [32]int16
}

// undo adds to each number what the ones before it foretell, in place. The weights learn as
// they go.
func (p *predictor) undo(x []int32, width int) {
	if p.n == 0 || len(x) == 0 {
		return
	}
	cut := 32 - width
	first := p.n + 1
	if p.n == 31 { // only the differences
		first = len(x)
	}
	for i := 1; i < min(first, len(x)); i++ {
		x[i] = (x[i] + x[i-1]) << cut >> cut
	}
	half := int32(1) << p.shift >> 1
	weights := p.weights[:p.n]
	for i := first; i < len(x); i++ {
		before := x[i-first : i]
		base, near := before[0], before[1:]
		sum := half
		for k, w := range weights {
			sum += int32(w) * (near[len(near)-1-k] - base)
		}
		missed := x[i]
		x[i] = (missed + base + sum>>p.shift) << cut >> cut
		if missed == 0 {
			continue
		}
		turn := int32(1)
		if missed < 0 {
			turn = -1
		}
		for k := p.n - 1; k >= 0; k-- {
			d := base - near[len(near)-1-k]
			sign := d>>31 | int32(uint32(-d)>>31)
			sign *= turn
			weights[k] -= int16(sign)
			missed -= int32(p.n-k) * (sign * d >> p.shift)
			if missed*turn <= 0 {
				break
			}
		}
	}
}
