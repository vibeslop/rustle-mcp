package media

import (
	"context"
	"errors"
	"math"
	"runtime"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/aac"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// PCM is decoded samples, one slice per channel, -1..1.
type PCM struct {
	Channels [][]float32
	Rate     int
	// Gaps are sample ranges [first, last) filled with zeros because
	// no packet covered them. These are not observations of silence.
	Gaps [][2]int
}

type PCMOptions struct {
	// Rate is the samples a second to return.
	Rate int
	Mono bool
	// Offset is the timeline time of the file's start.
	Offset float64
}

// preroll is how long before a moment decoding starts, for decoders to settle: each packet
// overlaps the one before, and MP3 keeps some of a frame's bytes in the frames before it.
const preroll = 0.12

// stretch is a run of consecutive packets decoded by one worker.
type stretch struct {
	out     [][]float32
	at      []float64 // when each packet is shown, NaN when its container doesn't say
	lengths []int
	rate    int
	err     error
}

// DecodePCM decodes [start, end) of the first audio track.
func DecodePCM(ctx context.Context, input string, start, end float64, s *rustle.Settings, o PCMOptions) (*PCM, error) {
	f, err := open(ctx, input)
	if err != nil {
		return nil, err
	}
	t := f.First(container.Audio)
	if t == nil {
		return nil, rustle.NoAudioTrack("")
	}
	if audioDecoders[t.Codec] == nil && t.Codec != "pcm" {
		return nil, unsupported(t)
	}
	from := math.Max(0, start-o.Offset)
	to := math.Max(from+0.001, end-o.Offset)
	if to-from <= decodeSeconds {
		return decodeSpan(ctx, f, t, from, to, s, o)
	}
	all := &PCM{Rate: o.Rate}
	var nothing error
	for at := from; at < to; at += decodeSeconds {
		piece, err := decodeSpan(ctx, f, t, at, math.Min(to, at+decodeSeconds), s, o)
		if rustle.HasCode(err, "NO_AUDIO") {
			nothing = err
			continue // A hole, or the end.
		}
		if err != nil {
			return nil, err
		}
		if all.Channels == nil {
			all.Channels = make([][]float32, len(piece.Channels))
			for c := range all.Channels {
				all.Channels[c] = make([]float32, 0, int(math.Ceil((to-from)*float64(o.Rate))))
			}
		}
		first := int(math.Round((at - from) * float64(o.Rate)))
		if available := len(all.Channels[0]); first > available {
			all.Gaps = append(all.Gaps, [2]int{available, first})
		}
		for _, missing := range piece.Gaps {
			all.Gaps = append(all.Gaps, [2]int{first + missing[0], first + missing[1]})
		}
		for c, have := range all.Channels {
			have = append(have, make([]float32, max(0, first-len(have)))...)
			all.Channels[c] = append(have[:first], piece.Channels[min(c, len(piece.Channels)-1)]...)
		}
	}
	if all.Channels == nil {
		return nil, nothing
	}
	return all, nil
}

// decodeSeconds is how much is decoded at once: ten minutes at the file's own rate would take
// 200 MB, half of what a free host has, to end as the 40 that are wanted.
const decodeSeconds = 120

func decodeSpan(ctx context.Context, f *container.File, t *container.Track, from, to float64, s *rustle.Settings, o PCMOptions) (*PCM, error) {
	nothing := rustle.Fail("No decodable audio exists in this span.", "NO_AUDIO", "Pass a span inside the media.")
	samples, err := f.Span(ctx, t, from-preroll, to+0.05)
	if err != nil {
		return nil, unreadable(ctx, err)
	}
	if len(samples) == 0 || (f.Duration > 0 && from >= f.Duration+0.5) {
		return nil, nothing
	}
	data, err := f.Load(ctx, t, samples)
	if err != nil {
		return nil, unreadable(ctx, err)
	}
	config := t.Config
	times := make([]float64, len(data))
	for i := range samples {
		times[i] = samples[i].At
		if i > 0 && samples[i-1].At == samples[i].At {
			// Packets that share a page or block share its time; only the first begins there.
			times[i] = math.NaN()
		}
	}
	if t.Stream && t.Codec != "pcm" {
		if config, data, times = packets(t, data, samples); len(data) == 0 {
			return nil, nothing
		}
	}
	workers := min(s.Workers, runtime.GOMAXPROCS(0))
	parts := make([]*stretch, min(workers, len(data)/32+1))
	var wait sync.WaitGroup
	for i := range parts {
		wait.Go(func() {
			parts[i] = decodeStretch(ctx, t, config, data, times, i*len(data)/len(parts), (i+1)*len(data)/len(parts))
		})
	}
	wait.Wait()
	if ctx.Err() != nil {
		return nil, rustle.Cancelled()
	}
	joined := &sound{}
	for _, p := range parts {
		if p.err != nil {
			if err == nil || errors.Is(p.err, codec.ErrUnsupported) {
				err = p.err
			}
			continue
		}
		joined.add(p)
	}
	if len(joined.runs) == 0 {
		if err != nil {
			return nil, unreadable(ctx, err)
		}
		return nil, nothing
	}
	pcm := joined.resample(from, min(to, joined.end()), o.Rate, workers)
	if len(pcm.Channels) == 0 || len(pcm.Channels[0]) == 0 {
		return nil, nothing
	}
	if o.Mono && len(pcm.Channels) > 1 {
		pcm.Channels = [][]float32{mix(t.Codec, pcm.Channels)}
	}
	return pcm, nil
}

// mix makes one channel of several. Films keep the voices in the middle speaker, where the
// average of six would leave them faint.
func mix(kind string, channels [][]float32) []float32 {
	weights := make([]float32, len(channels))
	for c := range weights {
		weights[c] = 1 / float32(len(channels))
	}
	const front, middle, back = 0.4, 0.56, 0.2
	if n := len(channels); n >= 5 {
		for c := range weights {
			weights[c] = back
		}
		switch kind {
		case "aac", "alac": // middle, left, right, …, bass
			weights[0], weights[1], weights[2] = middle, front, front
		case "vorbis", "opus": // left, middle, right, …, bass
			weights[0], weights[1], weights[2] = front, middle, front
		default: // left, right, middle, bass, …
			weights[0], weights[1], weights[2] = front, front, middle
		}
		if n >= 6 {
			bass := n - 1
			if kind != "aac" && kind != "alac" && kind != "vorbis" && kind != "opus" {
				bass = 3
			}
			weights[bass] = 0
		}
	}
	out := channels[0]
	for i, v := range out {
		out[i] = v * weights[0]
	}
	for c, w := range weights[1:] {
		for i, v := range channels[c+1] {
			out[i] += float32(v * w)
		}
	}
	return out
}

// packets finds the frames in pieces of a byte stream, and the time of the first frame to
// begin in each piece.
func packets(t *container.Track, pieces [][]byte, samples []container.Sample) (config []byte, out [][]byte, times []float64) {
	var data []byte
	begins := make([]int, len(pieces))
	for i, p := range pieces {
		begins[i] = len(data)
		data = append(data, p...)
	}
	switch t.Codec {
	case "aac":
		config, out = aac.Packets(data)
	case "opus":
		config, out = t.Config, container.OpusPackets(data)
	default:
		frame := container.MPEGFrame
		if t.Codec != "mp3" {
			frame = container.DolbyFrame
		}
		for i := 0; i+4 <= len(data); {
			size, _, _, _ := frame(data[i:])
			if size == 0 || i+size > len(data) {
				i++
				continue
			}
			// A header can turn up inside a frame; another one right behind it can't.
			if next, _, _, _ := frame(data[i+size:]); next == 0 && i+size+4 <= len(data) {
				i++
				continue
			}
			out = append(out, data[i:i+size])
			i += size
		}
	}
	times = make([]float64, len(out))
	piece := 0
	for i, p := range out {
		times[i] = math.NaN()
		// A packet is a slice of data, so the room behind it says where it lies.
		base := cap(data) - cap(p)
		if piece < len(begins) && base >= begins[piece] {
			for piece+1 < len(begins) && base >= begins[piece+1] {
				piece++
			}
			times[i] = samples[piece].At
			piece++
		}
	}
	return config, out, times
}

// decodePacket costs a damaged packet its own sound only, and never the program.
func decodePacket(d codec.Audio, data []byte) (channels [][]float32, err error) {
	defer codec.Rescue(&err)
	return d.Decode(data)
}

func decodeStretch(ctx context.Context, t *container.Track, config []byte, data [][]byte, times []float64, from, to int) *stretch {
	s := &stretch{}
	var d codec.Audio
	if t.Codec == "pcm" {
		d = &uncompressed{track: t}
	} else if d, s.err = audioDecoders[t.Codec](config); s.err != nil {
		return s
	}
	// The packets before it, for the decoder to settle on.
	settle := 0
	if t.Codec != "pcm" && t.Codec != "flac" {
		settle = min(from, 10)
	}
	var failed error
	good := 0
	for i := from - settle; i < to; i++ {
		if ctx.Err() != nil {
			s.err = ctx.Err()
			return s
		}
		channels, err := decodePacket(d, data[i])
		if err != nil {
			if failed == nil {
				failed = err
			}
			if errors.Is(err, codec.ErrUnsupported) {
				s.err = err
				return s
			}
		} else {
			good++
		}
		if i < from || len(channels) == 0 || len(channels[0]) == 0 {
			continue // The first Vorbis packet gives none, so its time isn't theirs.
		}
		if s.out == nil {
			s.out = make([][]float32, min(8, len(channels)))
			for c := range s.out {
				s.out[c] = make([]float32, 0, len(channels[c])*(to-from))
			}
			s.rate = d.Rate()
		}
		for c := range s.out {
			s.out[c] = append(s.out[c], channels[min(c, len(channels)-1)]...)
		}
		s.at, s.lengths = append(s.at, times[i]), append(s.lengths, len(channels[0]))
	}
	if good == 0 {
		s.err = failed
	}
	return s
}

// sound is decoded stretches in a row, each run a piece without gaps.
type sound struct {
	rate int
	runs []run
}

type run struct {
	at  float64
	out [][]float32
}

func (r *run) end(rate int) float64 { return r.at + float64(len(r.out[0]))/float64(rate) }

// gap is how far a packet's own time may be from where the ones before it end. Containers
// round times to a millisecond; more is a hole in the recording.
const gap = 0.05

func (x *sound) add(s *stretch) {
	if len(s.out) == 0 || s.rate == 0 {
		return
	}
	if x.rate == 0 {
		x.rate = s.rate
	}
	if s.rate != x.rate {
		return
	}
	begin, at := 0, math.NaN()
	if n := len(x.runs); n > 0 {
		at = x.runs[n-1].end(x.rate)
	}
	flush := func(end int, at float64) {
		if end > begin {
			cut := make([][]float32, len(s.out))
			for c := range cut {
				cut[c] = s.out[c][begin:end]
			}
			x.runs = append(x.runs, run{at, cut})
		}
	}
	first := at
	place := 0
	for i, t := range s.at {
		now := first + float64(place-begin)/float64(x.rate)
		if !math.IsNaN(t) && (math.IsNaN(now) || math.Abs(t-now) > gap) {
			flush(place, first)
			begin, first = place, t
		}
		place += s.lengths[i]
	}
	if math.IsNaN(first) {
		first = 0
	}
	flush(place, first)
}

func (x *sound) end() float64 { return x.runs[len(x.runs)-1].end(x.rate) }

// read copies samples of a channel, with silence where there are none; from counts samples
// from the time origin.
func (x *sound) read(channel int, origin float64, from int, into []float32) {
	clear(into)
	for i := range x.runs {
		r := &x.runs[i]
		if channel >= len(r.out) {
			continue
		}
		at := int(math.Round((r.at-origin)*float64(x.rate))) - from
		src := r.out[channel]
		if at < 0 {
			if -at >= len(src) {
				continue
			}
			src, at = src[-at:], 0
		}
		if at < len(into) {
			copy(into[at:], src)
		}
	}
}

// resample is [from, to) at another rate, by a windowed sinc filter: everything the new
// rate can hold is kept, and nothing above it folds back.
func (x *sound) resample(from, to float64, rate, workers int) *PCM {
	count := max(0, int(math.Round((to-from)*float64(rate))))
	out := &PCM{Rate: rate, Channels: make([][]float32, len(x.runs[0].out))}
	// Runs already account for decoder preroll and packet rounding.
	pos := func(t float64) int { return min(count, max(0, int(math.Round((t-from)*float64(rate))))) }
	until := 0
	for _, r := range x.runs {
		if first := pos(r.at); first > until {
			out.Gaps = append(out.Gaps, [2]int{until, first})
		}
		until = max(until, pos(r.end(x.rate)))
	}
	if until < count {
		out.Gaps = append(out.Gaps, [2]int{until, count})
	}
	for c := range out.Channels {
		out.Channels[c] = make([]float32, count)
	}
	f := filterOf(x.rate, rate)
	// Whole periods of the filter, so that every part starts at its first phase.
	part := (rate/2/f.up + 1) * f.up
	type job struct{ channel, at int }
	jobs := make(chan job, len(out.Channels)*(count/part+1))
	for c := range out.Channels {
		for at := 0; at < count; at += part {
			jobs <- job{c, at}
		}
	}
	close(jobs)
	var wait sync.WaitGroup
	for range min(workers, len(jobs)) {
		wait.Go(func() {
			in := make([]float32, part/f.up*f.down+f.taps+f.down)
			for j := range jobs {
				x.read(j.channel, from, j.at/f.up*f.down-(f.taps/2-1), in)
				f.run(in, out.Channels[j.channel][j.at:min(count, j.at+part)])
			}
		})
	}
	wait.Wait()
	return out
}

// polyphase is a filter for changing the rate by up/down: one set of weights for each place
// an output sample can have between two input samples.
type polyphase struct {
	up, down, taps int
	weights        []float32
}

var (
	filterMu sync.Mutex
	filters  = map[[2]int]*polyphase{}
)

func filterOf(from, to int) *polyphase {
	filterMu.Lock()
	defer filterMu.Unlock()
	key := [2]int{from, to}
	if f := filters[key]; f != nil {
		return f
	}
	a, b := from, to
	for b != 0 {
		a, b = b, a%b
	}
	f := &polyphase{up: to / a, down: from / a}
	// Sixteen zero crossings on each side, and a cutoff just under the lower rate's limit.
	cutoff := min(1, float64(to)/float64(from)) * 0.96
	half := int(math.Ceil(16 / cutoff))
	f.taps = 2 * half
	if from == to {
		f.taps, half = 2, 1
	}
	f.weights = make([]float32, f.up*f.taps)
	for p := range f.up {
		w := f.weights[p*f.taps:][:f.taps]
		// run looks the weights up by how far past an input sample it is, in steps of 1/up.
		centre := float64(half-1) + float64(p)/float64(f.up)
		sum := 0.0
		for i := range w {
			d := float64(i) - centre
			v := 0.0
			if from == to {
				if d == 0 {
					v = 1
				}
			} else if math.Abs(d) < float64(half) {
				v = kaiser(d / float64(half))
				if d != 0 {
					v *= math.Sin(math.Pi*cutoff*d) / (math.Pi * cutoff * d)
				}
			}
			w[i] = float32(v)
			sum += v
		}
		for i := range w {
			w[i] = float32(float64(w[i]) / sum)
		}
	}
	filters[key] = f
	return f
}

func kaiser(x float64) float64 {
	const beta = 9
	return bessel(beta*math.Sqrt(1-x*x)) / bessel(beta)
}

func bessel(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1.0; term > 1e-12*sum; k++ {
		term *= x * x / (4 * k * k)
		sum += term
	}
	return sum
}

func (f *polyphase) run(in, out []float32) {
	at, phase := 0, 0
	for i := range out {
		w := f.weights[phase*f.taps:][:f.taps]
		x := in[at:][:len(w)]
		var a, b, c, d float32
		k := 0
		for ; k+4 <= len(w); k += 4 {
			a += x[k] * w[k]
			b += x[k+1] * w[k+1]
			c += x[k+2] * w[k+2]
			d += x[k+3] * w[k+3]
		}
		for ; k < len(w); k++ {
			a += x[k] * w[k]
		}
		out[i] = a + b + c + d
		phase += f.down
		at += phase / f.up
		phase %= f.up
	}
}

// uncompressed reads PCM.
type uncompressed struct {
	track *container.Track
	out   [][]float32
}

func (u *uncompressed) Rate() int     { return u.track.Rate }
func (u *uncompressed) Channels() int { return u.track.Channels }
func (u *uncompressed) Reset()        {}

func (u *uncompressed) Decode(data []byte) ([][]float32, error) {
	p, channels := u.track.PCM, u.track.Channels
	size := p.Bits / 8
	if size < 1 || size > 8 || channels < 1 {
		return nil, codec.ErrUnsupported
	}
	count := len(data) / (size * channels)
	if u.out == nil {
		u.out = make([][]float32, channels)
	}
	for c := range u.out {
		if cap(u.out[c]) < count {
			u.out[c] = make([]float32, count)
		}
		out := u.out[c][:count]
		u.out[c] = out
		for i := range out {
			b := data[(i*channels+c)*size:][:size]
			if size == 2 && !p.Float { // By far the most common.
				if p.Big {
					out[i] = float32(int16(uint16(b[0])<<8|uint16(b[1]))) / 32768
				} else {
					out[i] = float32(int16(uint16(b[1])<<8|uint16(b[0]))) / 32768
				}
				continue
			}
			v := uint64(0)
			for k := range b {
				if p.Big {
					v = v<<8 | uint64(b[k])
				} else {
					v |= uint64(b[k]) << (8 * k)
				}
			}
			switch {
			case p.Law != 0:
				out[i] = companded(byte(v), p.Law)
			case p.Float && size == 4:
				out[i] = math.Float32frombits(uint32(v))
			case p.Float && size == 8:
				out[i] = float32(math.Float64frombits(v))
			case p.Unsigned:
				out[i] = (float32(v) - 128) / 128
			default:
				out[i] = float32(float64(int64(v<<(64-8*size))) / (1 << 63))
			}
		}
	}
	return u.out, nil
}

// companded is a sample of G.711, telephones' 8-bit code.
func companded(b, law byte) float32 {
	if law == 'u' {
		b = ^b
		v := (int(b&15)<<3+132)<<(b>>4&7) - 132
		if b&0x80 != 0 {
			v = -v
		}
		return float32(v) / 32768
	}
	b ^= 0x55
	v := int(b&15)<<4 + 8
	if e := b >> 4 & 7; e > 0 {
		v = (v + 256) << (e - 1)
	}
	if b&0x80 == 0 {
		v = -v
	}
	return float32(v) / 32768
}
