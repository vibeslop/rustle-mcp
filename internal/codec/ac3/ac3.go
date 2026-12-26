// Package ac3 decodes Dolby Digital (AC-3) and Dolby Digital Plus (E-AC-3), the sound of DVDs,
// broadcasts and streamed films, after ETSI TS 102 366.
package ac3

import (
	"fmt"
	"math"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mdct"
)

const (
	block = 256 // samples
	// Channels are kept in the stream's order, with these two behind them.
	coupling = 5
	low      = 6
)

type decoder struct {
	rate, channels int
	last           int // samples of the last packet
	delay          [7][block]float32
	out            [][]float32
	noise          uint32
	r              bitstream.Reader
	frame          frame
	pcm            [6][]float32
	work           [2 * block]complex64
	half           [block]float32
}

// Header is what a frame says of itself.
type Header struct {
	Size, Blocks, Rate, Channels int
	// Extra is a frame with more channels, or another programme, to go with the one before.
	Extra bool
	plus  bool
	mode  int // acmod
	low   bool
	code  int // fscod, for the tables
	bsid  int
	kind  int // strmtyp
}

// Samples is how many a frame holds for each channel.
func (h *Header) Samples() int { return h.Blocks * block }

var kbps = [19]int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 448, 512, 576, 640}

// Parse reads the header of a frame.
func Parse(d []byte) (h Header, ok bool) {
	if len(d) < 8 || d[0] != 0x0b || d[1] != 0x77 {
		return h, false
	}
	h.bsid = int(d[5] >> 3)
	rates := [3]int{48000, 44100, 32000}
	switch {
	case h.bsid <= 10:
		size := int(d[4] & 63)
		h.code, h.mode = int(d[4]>>6), int(d[6]>>5)
		if h.code == 3 || size > 37 {
			return h, false
		}
		h.Rate, h.Blocks = rates[h.code]>>max(0, h.bsid-8), 6
		switch h.code {
		case 0:
			h.Size = kbps[size/2] * 4
		case 1:
			h.Size = (kbps[size/2]*1000*96/44100 + size&1) * 2
		case 2:
			h.Size = kbps[size/2] * 6
		}
		at := 3
		if h.mode&1 != 0 && h.mode != 1 {
			at += 2
		}
		if h.mode&4 != 0 {
			at += 2
		}
		if h.mode == 2 {
			at += 2
		}
		h.low = (int(d[6])<<8|int(d[7]))>>(15-at)&1 != 0
	case h.bsid <= 16:
		h.plus = true
		h.kind = int(d[2] >> 6)
		h.Extra = h.kind == 1 || d[2]>>3&7 != 0
		h.Size = (int(d[2]&7)<<8 | int(d[3]) + 1) * 2
		h.Blocks = [4]int{1, 2, 3, 6}[d[4]>>4&3]
		if h.code = int(d[4] >> 6); h.code == 3 {
			if h.code = int(d[4] >> 4 & 3); h.code == 3 {
				return h, false
			}
			h.Rate, h.Blocks = rates[h.code]/2, 6
		} else {
			h.Rate = rates[h.code]
		}
		h.mode, h.low = int(d[4]>>1&7), d[4]&1 != 0
	default:
		return h, false
	}
	h.Channels = full[h.mode]
	if h.low {
		h.Channels++
	}
	return h, true
}

// full is how many channels a mode has, without the low one.
var full = [8]int{2, 1, 2, 3, 3, 4, 4, 5}

// New makes a decoder. The frames say everything themselves.
func New([]byte) (codec.Audio, error) { return &decoder{noise: 1}, nil }

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }
func (d *decoder) Reset()        { d.delay = [7][block]float32{} }

func (d *decoder) Decode(packet []byte) (_ [][]float32, err error) {
	defer codec.Rescue(&err)
	for i := range d.pcm {
		d.pcm[i] = d.pcm[i][:0]
	}
	found := false
	for len(packet) > 0 {
		h, ok := Parse(packet)
		if !ok {
			break
		}
		if h.Extra { // The programme is whole without it.
			packet = packet[min(len(packet), h.Size):]
			continue
		}
		if h.Rate != d.rate || h.Channels != d.channels {
			if found {
				break
			}
			d.Reset()
			d.rate, d.channels = h.Rate, h.Channels
		}
		found = true
		before := len(d.pcm[0])
		bad := d.one(h, packet[:min(len(packet), h.Size)])
		if bad != nil {
			// Silence for what is missing.
			for c := range d.channels {
				d.pcm[c] = append(d.pcm[c][:before], make([]float32, h.Samples())...)
			}
			err = bad
		}
		packet = packet[min(len(packet), h.Size):]
	}
	if !found {
		err = fmt.Errorf("a Dolby Digital frame: %w", codec.ErrDamaged)
		for c := range d.channels {
			d.pcm[c] = append(d.pcm[c], make([]float32, d.last)...)
		}
	}
	d.last = len(d.pcm[0])
	d.out = d.out[:0]
	for c := range d.channels {
		d.out = append(d.out, d.pcm[c])
	}
	return d.out, err
}

var errFrame = fmt.Errorf("a Dolby Digital frame: %w", codec.ErrDamaged)

// places is where each channel of a mode goes in the usual order: left, right, center, low,
// and those behind.
func (h *Header) places() (p [7]int) {
	order := [8][]int{{0, 1}, {0}, {0, 1}, {0, 2, 1}, {0, 1, 2}, {0, 2, 1, 3}, {0, 1, 2, 3}, {0, 2, 1, 3, 4}}[h.mode]
	at := 2 // The low channel comes behind the front ones.
	if h.mode&1 != 0 && h.mode > 1 {
		at = 3
	}
	if h.mode == 1 {
		at = 1
	}
	for c, to := range order {
		if h.low && to >= at {
			to++
		}
		p[c] = to
	}
	p[low] = at
	return p
}

var (
	longBlock  = mdct.New(block)
	shortBlock = mdct.New(block / 2)
	// window is a Kaiser-Bessel derived one with an alpha of 5.
	window = func() []float32 {
		var sums [block + 1]float64
		total := 0.0
		for i := range sums {
			x := 2*float64(i)/block - 1
			x = 5 * math.Pi * math.Sqrt(1-float64(x*x))
			sum, term := 1.0, 1.0
			for k := 1.0; term > 1e-14*sum; k++ {
				term *= x * x / (4 * k * k)
				sum += term
			}
			total += sum
			sums[i] = total
		}
		w := make([]float32, block)
		for i := range w {
			w[i] = float32(math.Sqrt(sums[i] / total))
		}
		return w
	}()
)

// sound turns a channel's frequencies into its next samples.
func (d *decoder) sound(c, to int, x *[block]float32, short bool) {
	if short {
		// Two transforms one after the other, their frequencies interleaved.
		shortBlock.Inverse(d.half[:block/2], x[:], 2, d.work[:])
		shortBlock.Inverse(d.half[block/2:], x[1:], 2, d.work[:])
	} else {
		longBlock.Inverse(d.half[:], x[:], 1, d.work[:])
	}
	at := len(d.pcm[to])
	d.pcm[to] = append(d.pcm[to], d.delay[c][:]...)
	mdct.Rise(d.pcm[to][at:], d.half[:], window)
	mdct.Fall(d.delay[c][:], d.half[:], window)
}
