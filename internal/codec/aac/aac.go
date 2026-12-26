// Package aac decodes AAC audio (ISO/IEC 14496-3), the low-complexity profile. Of HE-AAC it
// decodes the core, half the sampling rate of the whole: what is left out are the highest
// octave, which is guessed from the one below, and in version 2 the stereo image. Rustle
// listens at 16 kHz, which the core covers.
package aac

import (
	"fmt"
	"math"
	"math/bits"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

var (
	errPacket = fmt.Errorf("AAC packet: %w", codec.ErrDamaged)
	errConfig = fmt.Errorf("AAC config: %w", codec.ErrDamaged)
)

var rates = [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

const frame = 1024

// The books that aren't for coefficients.
const (
	noise       = 13
	outOfPhase  = 14
	inPhase     = 15
	maxChannels = 8
	fullScale   = 1.0 / 32768
)

type reader struct {
	data []byte
	at   int
}

func (r *reader) peek() uint32 {
	i := r.at >> 3
	var v uint64
	if i+5 <= len(r.data) {
		d := r.data[i : i+5 : i+5]
		v = uint64(d[0])<<32 | uint64(d[1])<<24 | uint64(d[2])<<16 | uint64(d[3])<<8 | uint64(d[4])
	} else {
		for k := range 5 {
			v <<= 8
			if i+k < len(r.data) {
				v |= uint64(r.data[i+k])
			}
		}
	}
	return uint32(v << (r.at & 7) >> 8)
}

func (r *reader) u(n int) int {
	if n == 0 {
		return 0
	}
	v := r.peek() >> (32 - n)
	r.at += n
	return int(v)
}

func (r *reader) flag() bool { return r.u(1) != 0 }
func (r *reader) over() bool { return r.at > len(r.data)*8 }

// book finds code words: first by the next 9 bits, and for the longer ones by the rest in a
// table of their own.
type book struct {
	first [512]entry
	rest  []entry
}

// entry is a value and its code's length, or, where bits is negative, the place in rest and
// how many more bits to look at.
type entry struct {
	value uint16
	bits  int8
}

var codeBooks = sync.OnceValue(func() *[12]book {
	all := &[12]book{}
	for i, words := range books {
		b := &all[i]
		longest := [512]int{}
		for _, w := range words {
			if n := int(w >> 24); n > 9 {
				p := w & 0xffffff >> (n - 9)
				longest[p] = max(longest[p], n-9)
			}
		}
		for p, n := range longest {
			if n > 0 {
				b.first[p] = entry{uint16(len(b.rest)), int8(-n)}
				b.rest = append(b.rest, make([]entry, 1<<n)...)
			}
		}
		for value, w := range words {
			n, code := int(w>>24), int(w&0xffffff)
			e := entry{uint16(value), int8(n)}
			if n <= 9 {
				for k := range 1 << (9 - n) {
					b.first[code<<(9-n)+k] = e
				}
				continue
			}
			p := code >> (n - 9)
			at, size := int(b.first[p].value), longest[p]
			spare := size - (n - 9)
			for k := range 1 << spare {
				b.rest[at+code&(1<<(n-9)-1)<<spare+k] = e
			}
		}
	}
	return all
})

func (r *reader) word(b *book) int {
	v := r.peek()
	e := b.first[v>>23]
	if e.bits < 0 {
		e = b.rest[int(e.value)+int(v<<9>>(32+int(e.bits)))]
	}
	r.at += int(e.bits)
	return int(e.value)
}

// channel is one channel's part of a packet, and what the next needs of this one.
type channel struct {
	short       bool
	sequence    int
	shape       int
	lastShape   int
	bands       int   // scale factor bands sent
	groups      []int // windows in each group
	offsets     []int
	books       [8 * 64]uint8
	factors     [8 * 64]int16
	coefs       [frame]float32
	overlap     [frame]float32
	filters     [8][4]filter
	filterCount [8]int
}

// filter shapes the noise over time (temporal noise shaping): an all-pole filter over the
// coefficients.
type filter struct {
	length, order int
	down          bool
	poles         [21]float32
}

type decoder struct {
	rate, channels int
	rateIndex      int
	state          [maxChannels]channel
	out            [maxChannels][frame]float32
	views          [][]float32
	work           [frame / 2]complex64
	time           [2 * frame]float32
	masks          [8 * 64]bool
	random         uint32
	core           bool // the packets hold an HE-AAC core
}

// New makes a decoder from an AudioSpecificConfig.
func New(config []byte) (codec.Audio, error) {
	d, err := configure(&reader{data: config})
	if err != nil {
		return nil, err
	}
	return d, nil
}

// configure makes a decoder from the AudioSpecificConfig that comes next, and leaves the
// reader behind it.
func configure(r *reader) (*decoder, error) {
	kind := func() int {
		if v := r.u(5); v != 31 {
			return v
		}
		return 32 + r.u(6)
	}
	rate := func() (int, int) {
		i := r.u(4)
		if i == 15 {
			hz := r.u(24)
			nearest := 0
			for k, v := range rates {
				if max(v-hz, hz-v) < max(rates[nearest]-hz, hz-rates[nearest]) {
					nearest = k
				}
			}
			return hz, nearest
		}
		if i >= len(rates) {
			return 0, 0
		}
		return rates[i], i
	}
	object := kind()
	d := &decoder{random: 1}
	d.rate, d.rateIndex = rate()
	d.channels = r.u(4)
	if object == 5 || object == 29 {
		d.core = true
		rate()
		object = kind()
	}
	if object != 2 {
		return nil, fmt.Errorf("AAC object type %d: %w", object, codec.ErrUnsupported)
	}
	if r.flag() {
		return nil, fmt.Errorf("AAC frames of 960: %w", codec.ErrUnsupported)
	}
	if r.flag() {
		r.u(14)
	}
	r.flag()
	if r.over() || d.rate == 0 || d.channels > 7 {
		return nil, errConfig
	}
	switch d.channels {
	case 0:
		r.u(4)
		d.channels = r.layout()
	case 7:
		d.channels = 8
	}
	if d.channels == 0 || d.channels > maxChannels {
		return nil, errConfig
	}
	d.views = make([][]float32, d.channels)
	for i := range d.views {
		d.views[i] = d.out[i][:]
	}
	return d, nil
}

// layout counts the channels of a program_config_element.
func (r *reader) layout() (channels int) {
	r.u(2 + 4)
	front, side, back, low, data, coupling := r.u(4), r.u(4), r.u(4), r.u(2), r.u(3), r.u(4)
	if r.flag() {
		r.u(4)
	}
	if r.flag() {
		r.u(4)
	}
	if r.flag() {
		r.u(3)
	}
	for range front + side + back {
		channels += 1 + r.u(1)
		r.u(4)
	}
	for range low + data {
		r.u(4)
	}
	for range coupling {
		r.u(5)
	}
	r.at = (r.at + 7) &^ 7
	r.at += 8 * r.u(8)
	return channels + low
}

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }

func (d *decoder) Reset() {
	for i := range d.state {
		clear(d.state[i].overlap[:])
		d.state[i].lastShape = 0
	}
}

func (d *decoder) Decode(packet []byte) ([][]float32, error) {
	r := &reader{data: packet}
	at := 0
	fail := func(err error) ([][]float32, error) {
		for i := range d.views {
			clear(d.views[i])
			clear(d.state[i].overlap[:])
		}
		return d.views, err
	}
	for {
		kind := r.u(3)
		if kind == 7 || r.over() {
			break
		}
		switch kind {
		case 0, 3: // one channel, or the low frequencies
			r.u(4)
			if at+1 > d.channels {
				return fail(errPacket)
			}
			c := &d.state[at]
			if err := d.read(r, c, nil); err != nil {
				return fail(err)
			}
			d.finish(c, at)
			at++
		case 1: // a pair
			r.u(4)
			if at+2 > d.channels {
				// Parametric stereo's core, or a wrong configuration: heard all the same.
				return fail(errPacket)
			}
			if err := d.pair(r, &d.state[at], &d.state[at+1]); err != nil {
				return fail(err)
			}
			d.finish(&d.state[at], at)
			d.finish(&d.state[at+1], at+1)
			at += 2
		case 2:
			return fail(fmt.Errorf("AAC channel coupling: %w", codec.ErrUnsupported))
		case 4: // data
			r.u(4)
			aligned := r.flag()
			count := r.u(8)
			if count == 255 {
				count += r.u(8)
			}
			if aligned {
				r.at = (r.at + 7) &^ 7
			}
			r.at += count * 8
		case 5:
			r.u(4)
			r.layout()
		case 6: // filling, where HE-AAC puts what it adds
			count := r.u(4)
			if count == 15 {
				count += r.u(8) - 1
			}
			r.at += count * 8
		}
	}
	if at == 0 {
		return fail(errPacket)
	}
	for ; at < d.channels; at++ {
		clear(d.views[at])
	}
	return d.views, nil
}

func (d *decoder) pair(r *reader, left, right *channel) error {
	common := r.flag()
	mask := 0
	if common {
		if err := d.info(r, left); err != nil {
			return err
		}
		right.lastShape = right.shape
		right.short, right.sequence, right.shape, right.bands = left.short, left.sequence, left.shape, left.bands
		right.groups, right.offsets = append(right.groups[:0], left.groups...), left.offsets
		if mask = r.u(2); mask == 1 {
			for g := range left.groups {
				for b := range left.bands {
					d.masks[g*64+b] = r.flag()
				}
			}
		} else {
			fillWith(d.masks[:], mask == 2)
		}
	}
	var shared *channel
	if common {
		shared = left
	}
	if err := d.read(r, left, shared); err != nil {
		return err
	}
	if err := d.read(r, right, shared); err != nil {
		return err
	}
	if !common {
		return nil
	}
	window := 0
	for g, count := range left.groups {
		for b := range left.bands {
			at := g*64 + b
			kind := right.books[at]
			from, to := left.offsets[b], left.offsets[b+1]
			for w := window; w < window+count; w++ {
				l, s := left.coefs[w*128+from:w*128+to], right.coefs[w*128+from:w*128+to]
				switch {
				case kind == inPhase || kind == outOfPhase:
					scale := float32(math.Pow(0.5, 0.25*float64(right.factors[at])))
					// Mask 2 means mid and side everywhere but here (4.6.8.2.3). ffmpeg flips
					// these for it too; encoders don't combine the two.
					if (kind == outOfPhase) != (mask == 1 && d.masks[at]) {
						scale = -scale
					}
					for i, v := range l {
						s[i] = v * scale
					}
				case mask != 0 && d.masks[at] && kind == noise && left.books[at] == noise:
					// The same noise in both, each at its own level.
					ratio := float32(math.Exp2(0.25 * float64(right.factors[at]-left.factors[at])))
					for i, v := range l {
						s[i] = v * ratio
					}
				case mask != 0 && d.masks[at] && kind < noise && left.books[at] < noise:
					for i, v := range l {
						l[i], s[i] = v+s[i], v-s[i]
					}
				}
			}
		}
		window += count
	}
	return nil
}

func fillWith[T any](s []T, v T) {
	for i := range s {
		s[i] = v
	}
}

// info is ics_info: how the frame is cut into windows and bands.
func (d *decoder) info(r *reader, c *channel) error {
	r.flag()
	c.lastShape = c.shape
	c.sequence, c.shape = r.u(2), r.u(1)
	c.short = c.sequence == 2
	c.groups = append(c.groups[:0], 1)
	if c.short {
		c.bands = r.u(4)
		joined := r.u(7)
		for i := 6; i >= 0; i-- {
			if joined>>i&1 != 0 {
				c.groups[len(c.groups)-1]++
			} else {
				c.groups = append(c.groups, 1)
			}
		}
	} else {
		c.bands = r.u(6)
		if r.flag() {
			return fmt.Errorf("AAC prediction: %w", codec.ErrUnsupported)
		}
	}
	c.offsets = bandsOf(d.rateIndex, c.short)
	if c.bands >= len(c.offsets) {
		return errPacket
	}
	return nil
}

func bandsOf(rate int, short bool) []int {
	if short {
		return [13][]int{short96, short96, short96, short48, short48, short48, short24, short24, short16, short16, short16, short8, short8}[rate]
	}
	return [13][]int{long96, long96, long64, long48, long48, long32, long24, long24, long16, long16, long16, long8, long8}[rate]
}

// read is individual_channel_stream: one channel's coefficients.
func (d *decoder) read(r *reader, c, shared *channel) error {
	gain := r.u(8)
	if shared == nil {
		if err := d.info(r, c); err != nil {
			return err
		}
	}
	clear(c.coefs[:])
	// Which book each band uses, in runs.
	size, more := 5, 31
	if c.short {
		size, more = 3, 7
	}
	for g := range c.groups {
		for b := 0; b < c.bands; {
			kind, run := uint8(r.u(4)), 0
			for {
				v := r.u(size)
				run += v
				if v != more {
					break
				}
				if r.over() {
					return errPacket
				}
			}
			if kind == 12 || run > c.bands-b || run == 0 && r.over() {
				return errPacket
			}
			fillWith(c.books[g*64+b:][:run], kind)
			b += run
		}
	}
	if err := c.readFactors(r, gain); err != nil {
		return err
	}
	var pulses [4][2]int
	pulseCount := 0
	if r.flag() {
		if c.short {
			return errPacket
		}
		pulseCount = r.u(2) + 1
		at := r.u(6)
		if at >= len(c.offsets) {
			return errPacket
		}
		at = c.offsets[at]
		for i := range pulseCount {
			at += r.u(5)
			pulses[i] = [2]int{at, r.u(4)}
		}
		if at >= frame {
			return errPacket
		}
	}
	c.filterCount = [8]int{}
	if r.flag() {
		if err := c.readFilters(r); err != nil {
			return err
		}
	}
	if r.flag() {
		return fmt.Errorf("AAC gain control: %w", codec.ErrUnsupported)
	}
	return d.spectrum(r, c, pulses[:pulseCount])
}

func (c *channel) readFactors(r *reader, gain int) error {
	level, place, loud := gain, 0, gain-90
	firstNoise := true
	b0 := &codeBooks()[0]
	for g := range c.groups {
		for b := range c.bands {
			at := g*64 + b
			switch c.books[at] {
			case 0:
				c.factors[at] = 0
			case inPhase, outOfPhase:
				place += r.word(b0) - 60
				c.factors[at] = int16(place)
			case noise:
				if firstNoise {
					firstNoise = false
					loud += r.u(9) - 256
				} else {
					loud += r.word(b0) - 60
				}
				c.factors[at] = int16(loud)
			default:
				level += r.word(b0) - 60
				if level < 0 || level > 255 {
					return errPacket
				}
				c.factors[at] = int16(level)
			}
			if place < -500 || place > 500 || loud < -1000 || loud > 1000 {
				return errPacket
			}
		}
	}
	return nil
}

func (c *channel) readFilters(r *reader) error {
	windows, sizes := 1, [3]int{2, 6, 5}
	if c.short {
		windows, sizes = 8, [3]int{1, 4, 3}
	}
	for w := range windows {
		c.filterCount[w] = r.u(sizes[0])
		if c.filterCount[w] == 0 {
			continue
		}
		fine := r.u(1)
		for i := range c.filterCount[w] {
			f := &c.filters[w][i]
			f.length, f.order = r.u(sizes[1]), r.u(sizes[2])
			if f.order > 20 {
				return errPacket
			}
			if f.order == 0 {
				continue
			}
			f.down = r.flag()
			size := 3 + fine - r.u(1)
			// The coefficients are angles of reflection; a ladder of them makes the poles.
			steps := float64(int(1) << (2 + fine))
			f.poles = [21]float32{1}
			for m := 1; m <= f.order; m++ {
				v := r.u(size)
				v -= v >> (size - 1) << size
				by := (steps - 0.5) / (math.Pi / 2)
				if v < 0 {
					by = (steps + 0.5) / (math.Pi / 2)
				}
				k := float32(math.Sin(float64(v) / by))
				last := f.poles
				for i := 1; i < m; i++ {
					f.poles[i] = last[i] + float32(k*last[m-i])
				}
				f.poles[m] = k
			}
		}
	}
	return nil
}

// powers is v^(4/3) for coefficients up to the largest the escape codes can hold.
var powers = sync.OnceValue(func() *[8192]float32 {
	var t [8192]float32
	for i := range t {
		t[i] = float32(math.Pow(float64(i), 4.0/3))
	}
	return &t
})

// spectrum reads the coefficients and scales them.
func (d *decoder) spectrum(r *reader, c *channel, pulses [][2]int) error {
	all, power := codeBooks(), powers()
	var whole [16]int
	window := 0
	for g, count := range c.groups {
		for b := range c.bands {
			at := g*64 + b
			kind := int(c.books[at])
			from, to := c.offsets[b], c.offsets[b+1]
			if kind == 0 || kind >= outOfPhase {
				continue
			}
			if kind == noise {
				for w := window; w < window+count; w++ {
					band := c.coefs[w*128+from : w*128+to]
					var energy float32
					for i := range band {
						d.random = d.random*1664525 + 1013904223
						v := float32(int32(d.random)) / (1 << 31)
						band[i] = v
						energy += v * v
					}
					scale := float32(math.Exp2(0.25*float64(c.factors[at])) / math.Sqrt(float64(energy)+1e-20))
					for i := range band {
						band[i] *= scale
					}
				}
				continue
			}
			scale := float32(math.Exp2(0.25 * float64(c.factors[at]-100)))
			book := &all[kind]
			for w := window; w < window+count; w++ {
				band := c.coefs[w*128+from : w*128+to]
				hit := false
				for _, p := range pulses {
					hit = hit || p[0] >= from && p[0] < to
				}
				step := 2
				if kind < 5 {
					step = 4
				}
				for i := 0; i+step <= len(band); i += step {
					n := r.word(book)
					v := whole[:step]
					switch kind {
					case 1, 2:
						v[0], v[1], v[2], v[3] = n/27-1, n/9%3-1, n/3%3-1, n%3-1
					case 3, 4:
						v[0], v[1], v[2], v[3] = n/27, n/9%3, n/3%3, n%3
					case 5, 6:
						v[0], v[1] = n/9-4, n%9-4
					case 7, 8:
						v[0], v[1] = n>>3, n&7
					case 9, 10:
						v[0], v[1] = n/13, n%13
					case 11:
						v[0], v[1] = n/17, n%17
					}
					if kind != 1 && kind != 2 && kind != 5 && kind != 6 {
						for k := range v {
							if v[k] != 0 && r.u(1) != 0 {
								v[k] = -v[k]
							}
						}
					}
					if kind == 11 {
						for k, x := range v {
							if x != 16 && x != -16 {
								continue
							}
							ones := bits.LeadingZeros32(^r.peek())
							if ones > 8 {
								return errPacket
							}
							r.at += ones + 1
							size := 1<<(ones+4) + r.u(ones+4)
							if x < 0 {
								size = -size
							}
							v[k] = size
						}
					}
					if hit {
						for k := range v {
							for _, p := range pulses {
								if p[0] == from+i+k {
									if v[k] > 0 {
										v[k] += p[1]
									} else {
										v[k] -= p[1]
									}
								}
							}
						}
					}
					for k, x := range v {
						if x < 0 {
							band[i+k] = -power[-x&8191] * scale
						} else {
							band[i+k] = power[x&8191] * scale
						}
					}
				}
			}
			if r.over() {
				return errPacket
			}
		}
		window += count
	}
	return nil
}

// shapeNoise runs the filters over the coefficients (4.6.9).
func (d *decoder) shapeNoise(c *channel) {
	windows := 1
	limit := [13]int{31, 31, 34, 40, 42, 51, 46, 46, 42, 42, 42, 39, 39}[d.rateIndex]
	if c.short {
		windows = 8
		limit = 14
		if d.rateIndex < 3 {
			limit = [3]int{9, 9, 10}[d.rateIndex]
		}
	}
	limit = min(limit, c.bands)
	for w := range windows {
		top := len(c.offsets) - 1
		for i := range c.filterCount[w] {
			f := &c.filters[w][i]
			bottom := max(0, top-f.length)
			from, to := c.offsets[min(bottom, limit)], c.offsets[min(top, limit)]
			top = bottom
			if f.order == 0 || from >= to {
				continue
			}
			x := c.coefs[w*128:]
			at, step := from, 1
			if f.down {
				at, step = to-1, -1
			}
			for n := range to - from {
				v := x[at]
				for k := 1; k <= min(n, f.order); k++ {
					v -= float32(x[at-k*step] * f.poles[k])
				}
				x[at] = v
				at += step
			}
		}
	}
}

// finish turns a channel's coefficients into samples (4.6.11).
func (d *decoder) finish(c *channel, to int) {
	d.shapeNoise(c)
	out, over, time := &d.out[to], &c.overlap, &d.time
	forms, waves := twists(), windows()
	before, now := &waves[c.lastShape], &waves[c.shape]
	if c.short {
		copy(out[:448], over[:448])
		var joined [1152]float32
		copy(joined[:], over[448:])
		for w := range 8 {
			forms[1].inverse(time[:256], c.coefs[w*128:][:128], d.work[:], fullScale/128)
			rise := now[1]
			if w == 0 {
				rise = before[1]
			}
			for i := range 128 {
				joined[w*128+i] += time[i] * rise[i]
				joined[w*128+128+i] = float32(time[128+i] * now[1][127-i])
			}
		}
		copy(out[448:], joined[:576])
		clear(over[:])
		copy(over[:], joined[576:])
		return
	}
	forms[0].inverse(time[:], c.coefs[:], d.work[:], fullScale/1024)
	if c.sequence == 3 { // back from short windows
		copy(out[:448], over[:448])
		for i := range 128 {
			out[448+i] = over[448+i] + float32(time[448+i]*before[1][i])
		}
		for i := 576; i < frame; i++ {
			out[i] = over[i] + time[i]
		}
	} else {
		rise := before[0]
		for i := range out {
			out[i] = over[i] + float32(time[i]*rise[i])
		}
	}
	if c.sequence == 1 { // on to short windows
		copy(over[:448], time[frame:])
		for i := range 128 {
			over[448+i] = time[frame+448+i] * now[1][127-i]
		}
		clear(over[576:])
		return
	}
	fall := now[0]
	for i := range over {
		over[i] = time[frame+i] * fall[1023-i]
	}
}

// ADTS splits a stream that carries its configuration with every packet, as MPEG-TS and
// .aac files do. Garbage between packets is skipped.
func ADTS(data []byte) (config []byte, packets [][]byte) {
	for i := 0; i+7 <= len(data); {
		h := data[i:]
		size := int(h[3]&3)<<11 | int(h[4])<<3 | int(h[5])>>5
		header := 7
		if h[1]&1 == 0 {
			header = 9
		}
		if h[0] != 0xff || h[1]&0xf6 != 0xf0 || size <= header || i+size > len(data) {
			i++
			continue
		}
		if config == nil {
			object, rate, channels := h[2]>>6+1, h[2]>>2&15, h[2]&1<<2|h[3]>>6
			config = []byte{object<<3 | rate>>1, rate<<7 | channels<<3}
		}
		packets = append(packets, h[header:size])
		i += size
	}
	return config, packets
}

// Packets splits a stream that says itself what it holds, in either of the two forms MPEG-TS
// has. The packets are pieces of data, which LATM changes.
func Packets(data []byte) (config []byte, packets [][]byte) {
	if config, packets = latm(data); len(packets) > 0 {
		return config, packets
	}
	return ADTS(data)
}

// latm splits a LOAS/LATM stream (ISO/IEC 14496-3, 1.7), the form television uses. Its
// packets needn't begin on whole bytes: each is moved to the start of the frame it is in.
func latm(data []byte) (config []byte, packets [][]byte) {
	size := func(i int) int {
		if i+3 > len(data) || data[i] != 0x56 || data[i+1]&0xe0 != 0xe0 {
			return 0
		}
		return 3 + (int(data[i+1]&0x1f)<<8 | int(data[i+2]))
	}
	// Not every frame says how it is made. Those before the first that does are made like it.
	var m multiplex
	for i := 0; i+3 <= len(data) && m.frames == 0; {
		n := size(i)
		if n == 0 || i+n > len(data) || (i+n+3 <= len(data) && size(i+n) == 0) {
			i++
			continue
		}
		if r := (&reader{data: data[i+3 : i+n]}); !r.flag() && !m.read(r) {
			m = multiplex{}
		}
		i += n
	}
	for i := 0; i+3 <= len(data); {
		n := size(i)
		// The mark can turn up inside a frame; another one right behind it can't.
		if n == 0 || i+n > len(data) || (i+n+3 <= len(data) && size(i+n) == 0) {
			i++
			continue
		}
		body := data[i+3 : i+n]
		r := &reader{data: body}
		if !r.flag() && !m.read(r) {
			m = multiplex{}
		}
		at := 0
		for range m.frames {
			length := 0
			for !r.over() {
				b := r.u(8)
				length += b
				if b != 255 {
					break
				}
			}
			if length == 0 || r.at+8*length > 8*len(body) {
				break
			}
			for k := range length {
				body[at+k] = byte(r.u(8))
			}
			packets = append(packets, body[at:at+length])
			at += length
		}
		if m.frames > 0 && config == nil {
			config = m.config
		}
		i += n
	}
	return config, packets
}

// multiplex is what a StreamMuxConfig says about the frames that follow it.
type multiplex struct {
	frames int // in each element
	config []byte
}

// read reads one with a single program of a single layer, as every broadcaster sends.
func (m *multiplex) read(r *reader) bool {
	number := func() (v int) {
		for range 1 + r.u(2) {
			v = v<<8 | r.u(8)
		}
		return v
	}
	newer := r.flag()
	if newer {
		if r.flag() {
			return false
		}
		number()
	}
	r.flag()
	m.frames = 1 + r.u(6)
	if r.u(4) != 0 || r.u(3) != 0 {
		return false
	}
	length := 0
	if newer {
		length = number()
	}
	from := r.at
	if d, err := configure(r); err != nil || d == nil {
		return false
	}
	if !newer {
		length = r.at - from
	}
	r.at = from
	m.config = nil
	for ; length > 0; length -= 8 {
		n := min(8, length)
		m.config = append(m.config, byte(r.u(n)<<(8-n)))
	}
	if r.u(3) != 0 {
		return false
	}
	r.u(8)
	if r.flag() {
		if newer {
			number()
		} else {
			for more := true; more && !r.over(); {
				more = r.flag()
				r.u(8)
			}
		}
	}
	if r.flag() {
		r.u(8)
	}
	return !r.over()
}
