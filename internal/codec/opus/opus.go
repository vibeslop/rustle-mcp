// Package opus decodes Opus (RFC 6716), the sound of YouTube's WebM streams, of voice
// messages and calls. It is written after the reference decoder in the RFC; see LICENSE.
package opus

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

type decoder struct {
	channels int
	gain     float32
	streams  []*stream
	// from says which stream and which of its channels each output channel is; -1 is silence.
	from []int
	out  [][]float32
}

// stream is one of the mono or stereo streams a packet can hold.
type stream struct {
	channels int
	silk     *silk
	celt     *celt
	// before is what the last frame was, and joined whether a spare CELT frame led out of it.
	before, joined int
	out            [][]float32
	extra, more    [][]float32
}

const (
	none = iota
	speech
	hybrid
	music
)

// New reads an OpusHead header without its first eight bytes; nil is plain stereo.
func New(config []byte) (codec.Audio, error) {
	d := &decoder{channels: 2, gain: 1}
	count, coupled := 1, 1
	mapping := []byte{0, 1}
	if len(config) >= 11 {
		d.channels = int(config[1])
		d.gain = float32(math.Pow(10, float64(int16(binary.LittleEndian.Uint16(config[8:])))/(20*256)))
		switch {
		case config[10] == 0 && d.channels <= 2:
			coupled = d.channels - 1
		case len(config) >= 13+d.channels:
			count, coupled, mapping = int(config[11]), int(config[12]), config[13:13+d.channels]
		default:
			return nil, fmt.Errorf("Opus header: %w", codec.ErrDamaged)
		}
	}
	if d.channels == 0 || count == 0 || coupled > count {
		return nil, fmt.Errorf("Opus header: %w", codec.ErrDamaged)
	}
	for i := range count {
		channels := 1
		if i < coupled {
			channels = 2
		}
		d.streams = append(d.streams, newStream(channels))
	}
	for i := range d.channels {
		at := int(mapping[i])
		switch {
		case at < 2*coupled:
		case at < count+coupled:
			// Mono streams come after the pairs: count them as if they were pairs too.
			at = 2 * (at - coupled)
		default:
			at = -1
		}
		d.from = append(d.from, at)
		d.out = append(d.out, make([]float32, 5760))
	}
	return d, nil
}

func newStream(channels int) *stream {
	s := &stream{channels: channels, silk: newSILK(channels), celt: newCELT(channels)}
	for range channels {
		s.out = append(s.out, make([]float32, 5760))
		s.extra = append(s.extra, make([]float32, 240))
	}
	return s
}

func (d *decoder) Rate() int     { return 48000 }
func (d *decoder) Channels() int { return d.channels }

func (d *decoder) Reset() {
	for _, s := range d.streams {
		s.silk.reset()
		s.celt.reset()
		s.before, s.joined = none, 0
	}
}

func (d *decoder) Decode(packet []byte) ([][]float32, error) {
	n := 0
	var failed error
	for i, s := range d.streams {
		frames, size, rest, err := split(packet, i < len(d.streams)-1)
		if err != nil {
			failed = err
			frames, size, rest = nil, 960, nil
			if len(packet) > 0 {
				size = frameSize(packet[0])
			}
		}
		if i == 0 {
			n = max(1, len(frames)) * size
		}
		for ch := range s.channels {
			clear(s.out[ch][:n])
		}
		if n == len(frames)*size {
			for k, f := range frames {
				at := make([][]float32, s.channels)
				for ch := range at {
					at[ch] = s.out[ch][k*size : (k+1)*size]
				}
				s.frame(packet[0], f, at, size)
			}
		}
		packet = rest
	}
	out := make([][]float32, d.channels)
	for ch, at := range d.from {
		out[ch] = d.out[ch][:n]
		if at < 0 {
			clear(out[ch])
			continue
		}
		in := d.streams[at/2].out[at%2][:n]
		for i, v := range in {
			out[ch][i] = v * d.gain
		}
	}
	return out, failed
}

func frameSize(toc byte) int {
	size := int(toc >> 3 & 3)
	switch {
	case toc&0x80 != 0:
		return 120 << size
	case toc&0x60 == 0x60:
		return 480 << (size & 1)
	case size == 3:
		return 2880
	}
	return 480 << size
}

// split takes a packet's frames apart (section 3.2). A packet with more streams after it
// says where it ends (appendix B).
func split(p []byte, delimited bool) (frames [][]byte, size int, rest []byte, err error) {
	bad := fmt.Errorf("Opus packet: %w", codec.ErrDamaged)
	if len(p) == 0 {
		return nil, 0, nil, bad
	}
	toc := p[0]
	size = frameSize(toc)
	p = p[1:]
	length := func() int {
		if len(p) == 0 {
			return -1
		}
		n := int(p[0])
		if n < 252 {
			p = p[1:]
			return n
		}
		if len(p) < 2 {
			return -1
		}
		n += 4 * int(p[1])
		p = p[2:]
		return n
	}
	count, equal, padding := 1, true, 0
	switch toc & 3 {
	case 1:
		count = 2
	case 2:
		count, equal = 2, false
	case 3:
		if len(p) == 0 {
			return nil, 0, nil, bad
		}
		b := p[0]
		p = p[1:]
		count, equal = int(b&63), b&0x80 == 0
		for more := b&0x40 != 0; more; {
			if len(p) == 0 {
				return nil, 0, nil, bad
			}
			more = p[0] == 255
			padding += int(p[0])
			if more {
				padding--
			}
			p = p[1:]
		}
	}
	if count == 0 || count*size > 5760 {
		return nil, 0, nil, bad
	}
	sizes := make([]int, count)
	sum := 0
	if !equal {
		for i := range count - 1 {
			sizes[i] = length()
			if sizes[i] < 0 {
				return nil, 0, nil, bad
			}
			sum += sizes[i]
		}
	}
	last := len(p) - padding - sum
	if delimited {
		if last = length(); last < 0 {
			return nil, 0, nil, bad
		}
	} else if equal && last >= 0 {
		if last%count != 0 {
			return nil, 0, nil, bad
		}
		last /= count
	}
	sizes[count-1] = last
	if equal {
		for i := range sizes {
			sizes[i] = last
		}
	}
	for _, n := range sizes {
		if n < 0 || n > len(p) {
			return nil, 0, nil, bad
		}
		frames = append(frames, p[:n])
		p = p[n:]
	}
	return frames, size, p[min(padding, len(p)):], nil
}

// frame decodes one frame into out, which is all zeros.
func (s *stream) frame(toc byte, data []byte, out [][]float32, size int) {
	// Nothing is sent while nobody speaks.
	if len(data) <= 1 {
		return
	}
	mode, wideness := speech, int(toc>>5&3)
	switch {
	case toc&0x80 != 0:
		mode = music
	case toc&0x60 == 0x60:
		mode = hybrid
	}
	coded := 1 + int(toc>>2&1)
	last := bands
	switch mode {
	case music:
		last = [4]int{13, 17, 19, 21}[wideness]
	case hybrid:
		last = 19 + int(toc>>3&2)
	}
	r := newReader(data)
	// Where the two halves take over from each other, 5 ms of CELT covers the seam.
	spare, early := []byte(nil), false
	if mode != music {
		if s.before == music {
			s.silk.reset()
		}
		khz := 16
		if mode == speech {
			khz = 8 + 4*wideness
		}
		s.silk.decode(&r, out, size/48, khz, coded)
		need := 17
		if mode == hybrid {
			need += 20
		}
		if r.tell()+need <= 8*len(data) && (mode == speech || r.bit(12)) {
			early = r.bit(1)
			n := len(data) - (r.tell()+7)>>3
			if mode == hybrid {
				n = int(r.uniform(256)) + 2
			}
			if keep := len(data) - n; keep >= 0 && keep*8 >= r.tell() {
				spare = data[keep:]
				r.data = data[:keep]
			}
		}
	}
	seamEnd := bands
	if mode == speech {
		seamEnd = [4]int{13, 17, 17, 17}[wideness]
	} else {
		seamEnd = last
	}
	if spare != nil && early {
		q := newReader(spare)
		s.celt.decode(&q, s.extra, 1, coded, 0, seamEnd)
	}
	if mode != speech {
		if mode != s.before && s.before != none && s.joined == 0 {
			s.celt.reset()
		}
		start := 0
		if mode == hybrid {
			start = 17
		}
		sum := out
		if mode == hybrid {
			sum = s.scratch(size)
		}
		log := 0
		for short<<log < size {
			log++
		}
		s.celt.decode(&r, sum, log, coded, start, last)
		if mode == hybrid {
			for ch := range out {
				for i, v := range sum[ch] {
					out[ch][i] += v
				}
			}
		}
	} else if s.before == hybrid && !(spare != nil && early && s.joined == 1) {
		// CELT fades out over a frame of silence.
		q := newReader([]byte{0xff, 0xff})
		tail := s.scratch(120)
		s.celt.decode(&q, tail, 0, coded, 0, seamEnd)
		for ch := range out {
			for i, v := range tail[ch] {
				out[ch][i] += v
			}
		}
	}
	if spare != nil && !early {
		s.celt.reset()
		q := newReader(spare)
		s.celt.decode(&q, s.extra, 1, coded, 0, seamEnd)
		for ch := range out {
			fade(out[ch][size-120:], out[ch][size-120:], s.extra[ch][120:])
		}
	}
	if spare != nil && early {
		for ch := range out {
			copy(out[ch][:120], s.extra[ch][:120])
			fade(out[ch][120:240], s.extra[ch][120:], out[ch][120:240])
		}
	}
	s.before, s.joined = mode, 0
	if spare != nil && !early {
		s.joined = 1
	}
}

func (s *stream) scratch(n int) [][]float32 {
	if len(s.more) == 0 {
		for range s.channels {
			s.more = append(s.more, make([]float32, 960))
		}
	}
	out := make([][]float32, s.channels)
	for ch := range out {
		out[ch] = s.more[ch][:n]
	}
	return out
}

func fade(out, from, to []float32) {
	for i, w := range celtWindow {
		w *= w
		out[i] = from[i]*(1-w) + to[i]*w
	}
}
