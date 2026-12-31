package tools

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/media"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
	"github.com/vibeslop/rustle-mcp/v2/internal/source"
)

// hearingMargin is the sound heard around a span and then left out, so that a word on its
// edge is heard whole, and lands in one of two neighbouring calls.
const hearingMargin = 1.0

// soundtrack is a span's audio. Naming its sounds and writing down its speech run side by
// side and share the 40 ms detector's scores when they use the same samples.
type soundtrack struct {
	// from is where it starts, up to hearingMargin before the span.
	from, to float64
	origin   string
	mono     []float32
	// sides are the left and right of stereo, or nil.
	sides [][]float32
	gaps  [][2]int // missing samples, in ms on the recording clock

	fine, master         passResult
	findStrikes, observe sync.Once
	strikes              []acoustics.Strike
	stretches            []acoustics.Stretch
	evidence             acoustics.Evidence
}

var (
	decoding rustle.Flight[*soundtrack]
	// Even a ten-minute track too large for the cache can be shared while in use.
	playing sync.Map // key to weak.Pointer[soundtrack]
	tracks  trackCache
	passes  hearing.PassCache
)

// A seek and a change of language or crop often ask for almost the same
// samples. Keep short tracks through GC, including their spectra and scores.
// Long ones are only held while somebody is actually using them.
type trackCache struct {
	sync.Mutex
	recent []*soundtrack
}

func (b *trackCache) keep(s *soundtrack, limit int) {
	b.Lock()
	defer b.Unlock()
	if s != nil {
		b.recent = append([]*soundtrack{s}, b.recent...)
	}
	kept := b.recent[:0]
	for _, t := range b.recent {
		// Per sample: one float per channel, spectra, all overlapping
		// model outputs and their averages. Short spans still pay for one pass.
		cost := (1+len(t.sides))*4*len(t.mono) + 14*max(10*hearing.Rate, len(t.mono))
		if cost <= limit {
			kept = append(kept, t)
			limit -= cost
		}
	}
	clear(b.recent[len(kept):])
	b.recent = kept
}

func (b *trackCache) overlap(origin string, from, to float64) *soundtrack {
	b.Lock()
	defer b.Unlock()
	var best *soundtrack
	longest := 0.0
	for _, t := range b.recent {
		if t.origin != origin {
			continue
		}
		if common := min(to, t.to) - max(from, t.from); common > longest {
			best, longest = t, common
		}
	}
	return best
}

// Only the cache knows the recording's identity. A fresh resolution of a
// remote URL can have different audio. A local key already includes its revision.
func audioKey(c *rustle.Call, record *rustle.Record) string {
	return fmt.Sprintf("%s/%s/%d", c.Cache.Root, record.Key, mediaRevision(record))
}

// soundOf decodes the audio of [start, end), or joins whoever is listening to it already.
func soundOf(c *rustle.Call, record *rustle.Record, start, end float64) (*soundtrack, error) {
	// Align the finer clock while keeping a full second of speech context.
	from := max(0, math.Floor((start-hearingMargin)/hearing.StepSeconds+1e-9)*hearing.StepSeconds)
	to := min(end+hearingMargin, max(record.Duration, end))
	origin := audioKey(c, record)
	key := fmt.Sprintf("%s/%d/%d", origin, int64(math.Round(from*hearing.Rate)), int64(math.Round(to*hearing.Rate)))
	if held, ok := playing.Load(key); ok {
		if track := held.(weak.Pointer[soundtrack]).Value(); track != nil {
			return track, nil
		}
	}
	return decoding.Do(c.Ctx, key, func() (*soundtrack, error) {
		if held, ok := playing.Load(key); ok {
			if track := held.(weak.Pointer[soundtrack]).Value(); track != nil {
				return track, nil
			}
		}
		publish := func(track *soundtrack) *soundtrack {
			track.origin, track.to = origin, to
			playing.Range(func(key, held any) bool {
				if held.(weak.Pointer[soundtrack]).Value() == nil {
					playing.CompareAndDelete(key, held)
				}
				return true
			})
			tracks.keep(track, 52<<20)
			playing.Store(key, weak.Make(track))
			return track
		}
		if t := tracks.overlap(origin, from, to); t != nil && from >= t.from && to <= t.from+float64(len(t.mono))/hearing.Rate {
			part := &soundtrack{from: from, mono: slices.Clone(t.within(t.mono, from, to)), gaps: t.gaps}
			for _, side := range t.sides {
				part.sides = append(part.sides, slices.Clone(t.within(side, from, to)))
			}
			return publish(part), nil
		}
		own := *c.Shared()
		input, err := source.MediaInput(&own, record, "audio", from, to)
		if err != nil {
			return nil, err
		}
		pcm, err := media.DecodePCM(own.Ctx, input.Input, from, to, c.Settings, media.PCMOptions{Rate: hearing.Rate, Offset: input.Offset})
		if err != nil {
			return nil, err
		}
		if len(pcm.Channels) == 0 {
			return nil, rustle.NoAudioTrack(record.Title)
		}
		if len(pcm.Channels) == 2 && slices.Equal(pcm.Channels[0], pcm.Channels[1]) {
			// Most podcasts: ten minutes of each side and their mix are 115 MB of one sound.
			pcm.Channels = [][]float32{pcm.Channels[0]}
		}
		track := &soundtrack{from: from, mono: acoustics.Mono(pcm.Channels, hearing.Rate)}
		for _, gap := range pcm.Gaps {
			at := milliseconds(from)
			track.gaps = append(track.gaps, [2]int{at + gap[0]*1000/pcm.Rate, at + (gap[1]*1000+pcm.Rate-1)/pcm.Rate})
		}
		if len(pcm.Channels) == 2 {
			track.sides = pcm.Channels
		}
		return publish(track), nil
	})
}

// forSpeech lifts quiet passages before both speech detection and transcription.
// Sound measurements still need the original samples and detector scores.
func (s *soundtrack) forSpeech() *soundtrack {
	const step = hearing.Rate
	const target = 0.1 // -20 dBFS
	gain := func(at int) float32 {
		// Look a second each way. At the ends, keep a full window so a
		// pause at the edge of a request doesn't get amplified on its own.
		first := max(0, min(at-step, len(s.mono)-2*step))
		var peak float32
		for _, v := range s.mono[first:min(first+2*step, len(s.mono))] {
			peak = max(peak, v, -v)
			if peak >= target {
				return 1
			}
		}
		// Leave the bottom few counts of 16-bit audio alone and limit the boost to 42 dB.
		if peak > 0.0001 {
			return min(128, target/peak)
		}
		return 1
	}

	// Interpolate on the recording's clock. Each sample is in both
	// neighbouring windows, so neither gain can clip it.
	var mono []float32
	lo := -int(int64(math.Round(s.from*hearing.Rate)) % step)
	left := gain(lo)
	for ; lo < len(s.mono); lo += step {
		right := gain(lo + step)
		if left != 1 || right != 1 {
			if mono == nil {
				mono = slices.Clone(s.mono)
			}
			slope := (right - left) / step
			for i := max(0, lo); i < min(lo+step, len(mono)); i++ {
				mono[i] *= left + float32(float32(i-lo)*slope)
			}
		}
		left = right
	}
	if mono == nil {
		return s
	}
	return &soundtrack{from: s.from, to: s.to, mono: mono}
}

// within is the part of samples between two times.
func (s *soundtrack) within(samples []float32, start, end float64) []float32 {
	at := func(t float64) int {
		return max(0, min(len(samples), int(math.Round((t-s.from)*hearing.Rate))))
	}
	return samples[at(start):at(end)]
}

// The two detectors can run side by side. Speech needs the finer clock
// only, so a transcript never has to wait for the other model.
type passResult struct {
	mu    sync.Mutex
	ready atomic.Pointer[hearing.Analysis]
}

func (s *soundtrack) heard(ctx context.Context) ([][]float32, error) {
	a, err := s.score(ctx, &s.fine)
	if err != nil {
		return nil, err
	}
	return a.Steps, nil
}

func (s *soundtrack) score(ctx context.Context, p *passResult) (*hearing.Analysis, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.ready.Load(); a != nil {
		return a, nil
	}
	run := hearing.Timing
	if p == &s.master {
		run = hearing.Analyze
	}
	a, err := run(ctx, s.mono, int64(math.Round(s.from*hearing.Rate)), &passes, 0)
	if err != nil {
		return nil, err
	}
	p.ready.Store(a)
	return a, nil
}

// Use the surrounding audio to measure the background even for a strike
// exactly on a requested boundary.
func (s *soundtrack) attacks(start, end float64) ([]acoustics.Strike, []acoustics.Stretch) {
	s.findStrikes.Do(func() {
		a := acoustics.Audio{Rate: hearing.Rate, Channels: [][]float32{s.mono}}
		s.strikes, s.stretches = a.Scan()
	})
	var out []acoustics.Strike
	for _, hit := range s.strikes {
		at := rustle.MS(s.from + hit.At)
		if at >= start && at < end {
			out = append(out, acoustics.Strike{At: at - start, Rise: hit.Rise})
		}
	}
	var sustained []acoustics.Stretch
	for _, v := range s.stretches {
		if part, ok := v.Within(start-s.from, end-s.from); ok {
			sustained = append(sustained, part)
		}
	}
	return out, sustained
}

// Called after attacks and heard. No class scores or names enter a print.
func (s *soundtrack) observations(start, end float64) acoustics.Evidence {
	s.observe.Do(func() {
		a := acoustics.Audio{Rate: hearing.Rate, Channels: s.sides}
		if len(a.Channels) == 0 {
			a.Channels = [][]float32{s.mono}
		}
		db, n := s.master.ready.Load().Spectrum()
		s.evidence = a.Observe(s.from, db, n, s.strikes)
		for _, gap := range s.gaps {
			s.evidence.Unheard(gap[0], gap[1])
		}
	})
	return s.evidence.Within(milliseconds(start), milliseconds(end))
}
