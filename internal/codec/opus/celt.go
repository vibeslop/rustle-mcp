package opus

import (
	"math"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mdct"
)

// CELT is Opus's transform half: music, and everything above 8 kHz (RFC 6716, section 4.3).

const (
	bands   = 21
	short   = 120
	overlap = 120
	history = 2048
)

var transforms = [4]*mdct.Transform{mdct.New(short), mdct.New(2 * short), mdct.New(4 * short), mdct.New(8 * short)}

type celt struct {
	// channels is how many the output has; the stream's own number can change by the packet.
	channels int
	// sound is the last 2048 samples of each channel, then the next frame's overlap.
	sound                     [2][history + overlap]float32
	energy, last, last2       [2 * bands]float32
	pitch, pitchOld           int
	gain, gainOld             float32
	taps, tapsOld             int
	emphasis                  [2]float32
	seed                      uint32
	x, freq                   [2 * 960]float32
	norm                      [2 * 800]float32
	scratch                   [176]float32
	work                      []complex64
	made                      [960]float32
	masks                     [2 * bands]uint8
	pulses, fine, limit       [bands]int
	boost, resolution         [bands]int
	first                     [bands]bool
	start, end, size, coded   int
	stream, spread, intensity int
}

func newCELT(channels int) *celt {
	c := &celt{channels: channels, work: make([]complex64, 960)}
	c.reset()
	return c
}

func (c *celt) reset() {
	clear(c.sound[0][:])
	clear(c.sound[1][:])
	clear(c.energy[:])
	for i := range c.last {
		c.last[i], c.last2[i] = -28, -28
	}
	c.pitch, c.pitchOld, c.gain, c.gainOld, c.taps, c.tapsOld = 0, 0, 0, 0, 0, 0
	c.emphasis = [2]float32{}
	c.seed = 0
}

var tapset = []uint8{2, 1, 0}
var spreadCDF = []uint8{25, 23, 2, 0}
var trimCDF = []uint8{126, 124, 119, 109, 87, 41, 19, 9, 4, 2, 0}
var smallEnergy = []uint8{2, 1, 0}

// decode reads one frame of 120<<size samples and writes it to out, a slice per channel.
// stream is how many channels the frame holds.
func (c *celt) decode(r *reader, out [][]float32, size, stream, start, end int) {
	n := short << size
	c.size, c.stream, c.start, c.end = size, stream, start, end
	total := len(r.data) * 8
	if stream == 1 {
		for i := range bands {
			c.energy[i] = max(c.energy[i], c.energy[bands+i])
		}
	}
	silence := false
	if tell := r.tell(); tell >= total {
		silence = true
	} else if tell == 1 {
		silence = r.bit(15)
	}
	if silence {
		r.total += total - r.tell()
	}
	var gain float32
	pitch, taps := 0, 0
	if start == 0 && r.tell()+16 <= total && r.bit(1) {
		octave := int(r.uniform(6))
		pitch = 16<<octave + int(r.raw(4+octave)) - 1
		level := r.raw(3)
		if r.tell()+2 <= total {
			taps = r.symbol(tapset, 2)
		}
		gain = 0.09375 * float32(level+1)
	}
	transient := size > 0 && r.tell()+3 <= total && r.bit(3)
	intra := r.tell()+3 <= total && r.bit(3)
	c.coarse(r, intra)
	c.resolutions(r, transient)
	c.spread = 2
	if r.tell()+4 <= total {
		c.spread = r.symbol(spreadCDF, 5)
	}

	for i := range bands {
		width := (celtBands[i+1] - celtBands[i]) << size
		c.limit[i] = (int(cacheCaps[bands*(2*size+stream-1)+i]) + 64) * stream * width >> 2
	}
	left := total << 3
	likely := 6
	tell := r.tellFrac()
	for i := start; i < end; i++ {
		width := stream * (celtBands[i+1] - celtBands[i]) << size
		step := min(width<<3, max(6<<3, width))
		logp, boost := likely, 0
		for tell+logp<<3 < left && boost < c.limit[i] {
			set := r.bit(logp)
			tell = r.tellFrac()
			if !set {
				break
			}
			boost += step
			left -= step
			logp = 1
		}
		c.boost[i] = boost
		if boost > 0 {
			likely = max(2, likely-1)
		}
	}
	trim := 5
	if tell+6<<3 <= left {
		trim = r.symbol(trimCDF, 7)
	}
	budget := total<<3 - r.tellFrac() - 1
	reserved := 0
	if transient && size >= 2 && budget >= (size+2)<<3 {
		reserved = 1 << 3
	}
	dual, balance := c.allocate(r, budget-reserved, trim)

	for i := start; i < end; i++ {
		if c.fine[i] > 0 {
			for ch := range stream {
				q := float32(r.raw(c.fine[i]))
				c.energy[ch*bands+i] += (q+0.5)*float32(int(1)<<(14-c.fine[i]))*(1.0/16384) - 0.5
			}
		}
	}

	clear(c.x[:stream*n])
	blocks := 1
	if transient {
		blocks = 1 << size
	}
	c.shapes(r, blocks, dual, total<<3-reserved, balance)
	fill := reserved > 0 && r.raw(1) == 1
	c.lastEnergy(r, total-r.tell())
	if fill {
		c.antiCollapse()
	}

	// The shapes get their bands' energy back.
	clear(c.freq[:])
	for ch := range stream {
		if silence {
			for i := range bands {
				c.energy[ch*bands+i] = -28
			}
			continue
		}
		for i := start; i < end; i++ {
			g := float32(math.Exp2(float64(min(32, c.energy[ch*bands+i]+energyMeans[i]))))
			x := c.x[ch*n+celtBands[i]<<size : ch*n+celtBands[i+1]<<size]
			f := c.freq[ch*n+celtBands[i]<<size:][:len(x)]
			for j, v := range x {
				f[j] = v * g
			}
		}
	}
	if c.channels == 2 && stream == 1 {
		copy(c.freq[n:2*n], c.freq[:n])
	}
	if c.channels == 1 && stream == 2 {
		for i := range n {
			c.freq[i] = (c.freq[i] + c.freq[n+i]) / 2
		}
	}

	for ch := range c.channels {
		s := c.sound[ch][:]
		copy(s, s[n:])
		clear(s[history+overlap-n:])
		f := c.freq[ch*n : (ch+1)*n]
		if transient {
			for b := range blocks {
				c.block(s[history-n+b*short:], f[b:], 0, blocks)
			}
		} else {
			c.block(s[history-n:], f, size, 1)
		}
		comb(s, history-n, short, max(c.pitchOld, 15), max(c.pitch, 15), c.gainOld, c.gain, c.tapsOld, c.taps)
		if size > 0 {
			comb(s, history-n+short, n-short, max(c.pitch, 15), max(pitch, 15), c.gain, gain, c.taps, taps)
		}
		m := c.emphasis[ch]
		o := out[ch][:n]
		for i, v := range s[history-n : history] {
			v += m
			m = 0.85000610 * v
			o[i] = v * (1.0 / 32768)
		}
		c.emphasis[ch] = m
	}
	c.pitchOld, c.gainOld, c.tapsOld = c.pitch, c.gain, c.taps
	c.pitch, c.gain, c.taps = pitch, gain, taps
	if size > 0 {
		c.pitchOld, c.gainOld, c.tapsOld = c.pitch, c.gain, c.taps
	}

	if stream == 1 {
		copy(c.energy[bands:], c.energy[:bands])
	}
	if transient {
		for i := range c.last {
			c.last[i] = min(c.last[i], c.energy[i])
		}
	} else {
		c.last2 = c.last
		c.last = c.energy
	}
	for ch := range 2 {
		for i := range bands {
			if i < start || i >= end {
				c.energy[ch*bands+i] = 0
				c.last[ch*bands+i], c.last2[ch*bands+i] = -28, -28
			}
		}
	}
	c.seed = r.rng
}

// block turns one block's frequencies into sound. The window is flat but for 120 samples at
// either end, where it overlaps its neighbours.
func (c *celt) block(out, x []float32, size, stride int) {
	n := short << size
	b := c.made[:n]
	transforms[size].Inverse(b, x, stride, c.work)
	mdct.Rise(out, b, celtWindow[:])
	copy(out[overlap:n], b[overlap/2:])
	mdct.Fall(out[n:], b, celtWindow[:])
}

var energyPrediction = [4]float32{29440.0 / 32768, 26112.0 / 32768, 21248.0 / 32768, 16384.0 / 32768}
var energyLeak = [4]float32{30147.0 / 32768, 22282.0 / 32768, 12124.0 / 32768, 6554.0 / 32768}

// coarse reads each band's energy to 6 dB, predicted from the last frame and the band below.
func (c *celt) coarse(r *reader, intra bool) {
	keep, leak, model := energyPrediction[c.size], energyLeak[c.size], &energyModel[c.size][0]
	if intra {
		keep, leak, model = 0, 4915.0/32768, &energyModel[c.size][1]
	}
	budget := len(r.data) * 8
	var below [2]float32
	for i := c.start; i < c.end; i++ {
		for ch := range c.stream {
			q := -1
			switch left := budget - r.tell(); {
			case left >= 15:
				p := 2 * min(i, 20)
				q = r.laplace(uint32(model[p])<<7, uint32(model[p+1])<<6)
			case left >= 2:
				q = r.symbol(smallEnergy, 2)
				q = q>>1 ^ -(q & 1)
			case left >= 1:
				q = 0
				if r.bit(1) {
					q = -1
				}
			}
			e := &c.energy[ch*bands+i]
			*e = keep*max(-9, *e) + below[ch] + float32(q)
			below[ch] += float32(q) - leak*float32(q)
		}
	}
}

// lastEnergy spends what is left of the frame on a last bit of energy here and there.
func (c *celt) lastEnergy(r *reader, left int) {
	for _, first := range []bool{false, true} {
		for i := c.start; i < c.end && left >= c.stream; i++ {
			if c.fine[i] >= 8 || c.first[i] != first {
				continue
			}
			for ch := range c.stream {
				q := float32(r.raw(1))
				c.energy[ch*bands+i] += (q - 0.5) * float32(int(1)<<(13-c.fine[i])) * (1.0 / 16384)
				left--
			}
		}
	}
}

// resolutions reads which bands trade time for frequency resolution.
func (c *celt) resolutions(r *reader, transient bool) {
	budget := len(r.data) * 8
	logp, next, row := 4, 5, 0
	if transient {
		logp, next, row = 2, 4, 4
	}
	reserve := c.size > 0 && r.tell()+logp+1 <= budget
	if reserve {
		budget--
	}
	now, changed := 0, 0
	for i := c.start; i < c.end; i++ {
		if r.tell()+logp <= budget {
			if r.bit(logp) {
				now ^= 1
			}
			changed |= now
		}
		c.resolution[i] = now
		logp = next
	}
	table := &tfSelect[c.size]
	if reserve && table[row+changed] != table[row+2+changed] && r.bit(1) {
		row += 2
	}
	for i := c.start; i < c.end; i++ {
		c.resolution[i] = int(table[row+c.resolution[i]])
	}
}

// antiCollapse puts noise into the short blocks that got no pulses, so that a band doesn't
// drop out for a few milliseconds after a transient.
func (c *celt) antiCollapse() {
	n := short << c.size
	for i := c.start; i < c.end; i++ {
		width := celtBands[i+1] - celtBands[i]
		depth := (1 + c.pulses[i]) / (width << c.size)
		most := 0.5 * float32(math.Exp2(-0.125*float64(depth)))
		scale := float32(1 / math.Sqrt(float64(width<<c.size)))
		for ch := range c.stream {
			a, b := c.last[ch*bands+i], c.last2[ch*bands+i]
			if c.stream == 1 {
				a, b = max(a, c.last[bands+i]), max(b, c.last2[bands+i])
			}
			rise := max(0, c.energy[ch*bands+i]-min(a, b))
			g := 2 * float32(math.Exp2(-float64(rise)))
			if c.size == 3 {
				g *= 1.41421356
			}
			g = min(most, g) * scale
			x := c.x[ch*n+celtBands[i]<<c.size:][:width<<c.size]
			filled := false
			for k := range 1 << c.size {
				if c.masks[i*c.stream+ch]>>k&1 == 1 {
					continue
				}
				for j := range width {
					c.seed = c.seed*1664525 + 1013904223
					if c.seed&0x8000 != 0 {
						x[j<<c.size+k] = g
					} else {
						x[j<<c.size+k] = -g
					}
				}
				filled = true
			}
			if filled {
				normalize(x, 1)
			}
		}
	}
}

func normalize(x []float32, gain float32) {
	e := float32(1e-15)
	for _, v := range x {
		e += v * v
	}
	g := gain / float32(math.Sqrt(float64(e)))
	for i := range x {
		x[i] *= g
	}
}

var combTaps = [3][3]float32{{0.3066406250, 0.2170410156, 0.1296386719}, {0.4638671875, 0.2680664062, 0}, {0.7998046875, 0.1000976562, 0}}

// comb is the pitch filter that gives a voice's harmonics back what coding took, moving
// from the last frame's pitch and gain to this one's over 120 samples.
func comb(s []float32, at, n, t0, t1 int, g0, g1 float32, taps0, taps1 int) {
	if g0 == 0 && g1 == 0 {
		return
	}
	a, b := combTaps[taps0], combTaps[taps1]
	for i := range 3 {
		a[i] *= g0
		b[i] *= g1
	}
	x0 := s[at-t0-2:][:n+4]
	x1 := s[at-t1-2:][:n+4]
	y := s[at:][:n]
	for i := range overlap {
		w := celtWindow[i] * celtWindow[i]
		v := 1 - w
		y[i] += v*(a[0]*x0[i+2]+a[1]*(x0[i+1]+x0[i+3])+a[2]*(x0[i]+x0[i+4])) +
			w*(b[0]*x1[i+2]+b[1]*(x1[i+1]+x1[i+3])+b[2]*(x1[i]+x1[i+4]))
	}
	if g1 == 0 {
		return
	}
	for i := overlap; i < n; i++ {
		y[i] += b[0]*x1[i+2] + b[1]*(x1[i+1]+x1[i+3]) + b[2]*(x1[i]+x1[i+4])
	}
}
