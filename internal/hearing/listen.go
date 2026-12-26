// Package hearing detects sounds, transcribes speech phonetically and groups speakers.
package hearing

import (
	"cmp"
	"context"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
)

const (
	// The model learned on 9.92 s. Keep 2.24 s in common: with no overlap the model
	// misses sounds that straddle a join.
	passColumns = 62
	passEvery   = 48
	// How far the evidence may fall within a sound, and how much stronger a
	// broader name has to be to displace a specific one.
	fades, certain = 0.5, 1.6
	// bridge joins what one sound does this close together, in seconds: beeps, barks and
	// knocks are one event. A pause as loud as the sound itself may only be something else
	// covering it, as talking covers an alarm, and may take covered seconds.
	bridge, covered = 1.5, 3.0
	// defaultEvents caps the events of one call.
	defaultEvents = 40
)

// Options changes what Listen reports.
type Options struct {
	// Offset is added to every time: where pcm starts on the video's timeline.
	Offset float64
	// SkipSpeech leaves out plain talking, for when the transcript already has it.
	// Whispers, shouts and laughter stay.
	SkipSpeech bool
	// MaxEvents keeps the most confident events; 0 is 40.
	MaxEvents int
	// Workers bounds the processors used; 0 is at most four, and half the machine's.
	Workers int
	// Steps are pcm's from Steps, for when something else needs them too.
	Steps [][]float32
	// Master holds Soundmaster's 160 ms rows for the same samples.
	Master *Analysis
}

// StepSamples and StepSeconds are how much of the audio one of Steps covers.
const (
	StepSamples = 4 * hop
	StepSeconds = fineSeconds
)

// Steps is how sure the frame-level model is of each of its labels at every 0.04 s of pcm.
// Listen and Write both start from it.
func Steps(ctx context.Context, pcm []float32, workers int) ([][]float32, error) {
	level := levels(pcm)
	if len(pcm) == 0 || slices.Max(level) < silentBelow {
		return nil, ctx.Err()
	}
	return stepwise(ctx, pcm, level, workers)
}

// Event is a sound heard from Start to End, in seconds. Several may sound at once. Times
// come in steps of 0.04 s, with starts moved to the exact attack when there is one.
type Event struct {
	Start, End float64
	// Sound is what it is, as specific as the model can tell: "dog barking".
	Sound string
	// Or is another plausible name, if any.
	Or string
	// Kind is the group it belongs to: "dog".
	Kind string
	// Details are instruments or genres heard within music; one ending in "?" is a guess.
	Details []string
	// Confidence ranks the evidence for this name. Likely means it cleared the
	// higher threshold for its kind. Otherwise its name is a guess.
	Confidence float64
	Likely     bool
}

// Report is everything heard in a stretch of audio.
type Report struct {
	Start, End float64
	Events     []Event
	// Dropped is how many less confident events MaxEvents left out.
	Dropped int
	// Level is the average loudness and Peak the loudest 10 ms, in dBFS.
	Level, Peak float64
	Silences    []Span
	Steps       []Step
	Hits        []Hit
}

// Listen reports what is heard in pcm: mono, 16 kHz (Rate), samples from -1 to 1.
func Listen(ctx context.Context, pcm []float32, o Options) (*Report, error) {
	r := &Report{Start: o.Offset, End: o.Offset + float64(len(pcm))/Rate, Level: quietest, Peak: quietest}
	if len(pcm) == 0 {
		return r, ctx.Err()
	}
	level := levels(pcm)
	if peak := slices.Max(level); math.IsNaN(peak) || math.IsInf(peak, 0) {
		// A damaged float file can hold samples that aren't numbers.
		pcm = slices.Clone(pcm)
		for i, v := range pcm {
			if v-v != 0 {
				pcm[i] = 0
			}
		}
		level = levels(pcm)
	}
	r.Level, r.Peak = average(level), slices.Max(level)
	r.Silences, r.Steps, r.Hits = silences(level), steps(level), hits(level)
	if r.Peak >= silentBelow {
		fine, coarse := o.Steps, o.Master
		if fine == nil {
			var err error
			fine, err = stepwise(ctx, pcm, level, o.Workers)
			if err != nil {
				return nil, err
			}
		}
		if coarse == nil {
			a, err := master.analyze(ctx, pcm, level, 0, nil, o.Workers)
			if err != nil {
				return nil, err
			}
			coarse = a
		}
		r.Events = events(coarse, fine, level, o.SkipSpeech)
	}
	most := o.MaxEvents
	if most <= 0 {
		most = defaultEvents
	}
	if len(r.Events) > most {
		r.Dropped = len(r.Events) - most
		slices.SortStableFunc(r.Events, func(a, b Event) int { return cmp.Compare(b.Confidence, a.Confidence) })
		r.Events = r.Events[:most]
	}
	slices.SortStableFunc(r.Events, func(a, b Event) int { return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(b.End, a.End)) })
	length := float64(len(pcm)) / Rate
	for i := range r.Events {
		r.Events[i].Start += o.Offset
		r.Events[i].End = min(r.Events[i].End, length) + o.Offset
	}
	for i := range r.Silences {
		r.Silences[i].Start += o.Offset
		r.Silences[i].End = min(r.Silences[i].End, length) + o.Offset
	}
	for i := range r.Steps {
		r.Steps[i].At += o.Offset
	}
	for i := range r.Hits {
		r.Hits[i].At += o.Offset
	}
	return r, nil
}

// Within selects events overlapping the requested interval and gives
// them relative times. A loud sound in the decoding margin cannot displace
// a quieter one inside the interval.
func (r *Report) Within(start, end float64) []Event {
	var out []Event
	for _, e := range r.Events {
		if e.End <= start || e.Start >= end {
			continue
		}
		e.Start = max(0, e.Start-start)
		e.End = min(e.End, end) - start
		out = append(out, e)
	}
	if len(out) > defaultEvents {
		slices.SortStableFunc(out, func(a, b Event) int { return cmp.Compare(b.Confidence, a.Confidence) })
		out = out[:defaultEvents]
		slices.SortStableFunc(out, func(a, b Event) int { return cmp.Compare(a.Start, b.Start) })
	}
	return out
}

// parallel does count pieces of work, each worker with its own space.
func parallel[S any](ctx context.Context, count, workers int, space func() S, work func(i int, s S)) {
	if workers <= 0 {
		workers = min(4, max(1, runtime.GOMAXPROCS(0)/2))
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(workers, count) {
		wg.Go(func() {
			s := space()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= count {
					return
				}
				work(i, s)
			}
		})
	}
	wg.Wait()
}

// silent is whether nothing is heard in frames [first, last): models asked about silence
// hear music in it.
func silent(level []float64, first, last int) bool {
	first, last = min(max(0, first), len(level)), min(max(0, last), len(level))
	return first >= last || slices.Max(level[first:last]) < silentBelow
}

// tracks is how much each sound of the table is heard at every step: 1 is its guess, and 2
// its sure.
func tracks(table []sound, steps [][]float32) [][]float32 {
	audible := make([]bool, len(steps))
	in, all := make([]float32, len(steps)*answers), make([]float32, len(steps)*len(table))
	for i, v := range steps {
		for k, p := range v {
			audible[i] = audible[i] || p > 0
			p = min(max(p, 1e-6), 1-1e-6)
			in[i*answers+k] = float32(math.Log(float64(p) / (1 - float64(p))))
		}
	}
	kinds().apply(all, in, len(steps), &workspace{})
	out := make([][]float32, len(table))
	for k := range table {
		out[k] = make([]float32, len(steps))
		for t := range steps {
			if audible[t] {
				out[k][t] = table[k].any.weigh(float32(1/(1+math.Exp(-float64(all[t*len(table)+k])))), 1.01)
			}
		}
	}
	return out
}

// median replaces each value by the middle one of three, so that a single odd step neither
// makes an event nor ends one.
func median(x []float32) {
	var before float32
	for i, v := range x {
		var after float32
		if i+1 < len(x) {
			after = x[i+1]
		}
		x[i] = max(min(before, v), min(max(before, v), after))
		before = v
	}
}

// joint checks Soundmaster's label evidence against a faster clock. Use
// nearby columns because the two detectors can disagree on the exact onset.
// The learned kind alone may still speak up, at a higher threshold.
func joint(s *sound, prior []float32, coarse *Analysis, fine [][]float32) ([]float32, []float32) {
	own := make([]float32, len(fine))
	steady := s.name == "speech" || s.name == "music"
	for t, row := range fine {
		none, best := float32(1), float32(0)
		for _, id := range s.fine {
			none *= 1 - row[id]
			best = max(best, row[id])
		}
		own[t] = 1 - none
		if steady {
			own[t] = best
		}
	}
	median(own)
	support := make([]float32, len(coarse.Steps))
	if !steady {
		for _, member := range s.members {
			if member.answer >= labelCount {
				continue
			}
			for t, row := range coarse.Steps {
				support[t] = max(support[t], row[member.answer])
			}
		}
	}
	together := make([]float32, len(fine))
	for t, v := range own {
		i := coarse.column(t)
		strength := float32(0)
		if steady {
			strength = v / 0.2
		} else if v > 0.0001 {
			peak := slices.Max(support[max(0, i-2):min(len(support), i+3)])
			strength = float32(math.Sqrt(float64(v*peak))) / 0.09
		}
		together[t] = max(0.85*prior[i], strength)
	}
	median(together)
	return together, own
}

func events(coarse *Analysis, fine [][]float32, level []float64, skipSpeech bool) []Event {
	table := soundTable()
	confidence := tracks(table, coarse.Steps)
	support := make([][]float32, len(table))
	for i := range table {
		confidence[i], support[i] = joint(&table[i], confidence[i], coarse, fine)
	}
	return detected(table, confidence, support, coarse, level, skipSpeech)
}

func detected(table []sound, confidence, support [][]float32, coarse *Analysis, level []float64, skipSpeech bool) []Event {
	type found struct {
		sound, first, last int // steps, last excluded
		score              float32
	}
	var all []found
	for i, heard := range confidence {
		before := len(all)
		for a := 0; a < len(heard); a++ {
			if heard[a] < fades {
				continue
			}
			b := a
			for b < len(heard) && heard[b] >= fades {
				b++
			}
			if score := slices.Max(heard[a:b]); score >= 1 {
				// Refine boundaries with the 40 ms detector where it has
				// support. A weak trace should not trim a clear solo result.
				peak := slices.Max(support[i][a:b])
				edge := min(float32(0.15), 0.35*peak)
				for t := a; t < b; t++ {
					if peak >= 0.02 && support[i][t] < edge {
						continue
					}
					if k := len(all) - 1; k >= before && joined(level, all[k].first, all[k].last, t) {
						all[k].last, all[k].score = t+1, max(all[k].score, score)
					} else {
						all = append(all, found{i, t, t + 1, score})
					}
				}
			}
			a = b
		}
	}
	var out []Event
	for i, e := range all {
		s := &table[e.sound]
		if skipSpeech && s.name == "speech" {
			continue
		}
		// A vaguer name for something already named adds nothing, and neither does a guess at
		// something more particular than what is far more certain.
		named := 0
		for j, other := range all {
			if i != j && (slices.Contains(table[other.sound].vaguer, e.sound) && other.score >= 0.8*e.score ||
				slices.Contains(s.vaguer, other.sound) && other.score >= certain*e.score) {
				named += max(0, min(e.last, other.last)-max(e.first, other.first))
			}
		}
		if 2*named >= e.last-e.first {
			continue
		}
		event := Event{Start: attack(level, e.first), End: float64(e.last) * StepSeconds, Kind: s.name}
		event.Sound, event.Details = s.called(coarse.Steps[coarse.column(e.first) : coarse.column(e.last-1)+1])
		event.Confidence, event.Likely = 0.5+0.3*float64(min(e.score, 2)-1), e.score >= 2 && s.any.sure != never
		out = append(out, event)
	}
	return single(out)
}

// joined is whether what sounded over steps [first, last) goes on at step next.
func joined(level []float64, first, last, next int) bool {
	pause := float64(next-last) * fineSeconds
	if pause <= bridge {
		return true
	}
	over := func(a, b int) float64 { return average(level[min(a*4, len(level)):min(b*4, len(level))]) }
	return pause <= covered && over(last, next) >= over(first, last)
}

// called is what to call s over some steps: its answers' best name, if one holds up. Music
// lists up to three details instead, instruments and genres.
func (s *sound) called(steps [][]float32) (string, []string) {
	type score struct {
		name  string
		value float32
	}
	var named []score
	for _, m := range s.members {
		if m.name == "" || m.finer == never {
			continue
		}
		top := float32(0)
		for _, row := range steps {
			top = max(top, row[m.answer])
		}
		if top < m.finer {
			continue
		}
		top = (top - m.finer) / (1.01 - m.finer)
		if i := slices.IndexFunc(named, func(n score) bool { return n.name == m.name }); i >= 0 {
			named[i].value = max(named[i].value, top)
		} else {
			named = append(named, score{m.name, top})
		}
	}
	slices.SortStableFunc(named, func(a, b score) int { return cmp.Compare(b.value, a.value) })
	if s.name == "music" {
		var details []string
		for _, n := range named[:min(3, len(named))] {
			if n.value < 0.3 {
				n.name += "?"
			}
			details = append(details, n.name)
		}
		return s.name, details
	}
	if len(named) > 0 {
		return named[0].name, nil
	}
	return s.name, nil
}

// attack is when the sound that starts at a step begins: the sharpest rise of at least 6 dB
// in 50 ms within 80 ms of it, or the step's own start.
func attack(level []float64, step int) float64 {
	best, at := 6.0, -1
	for i := max(5, step*4-8); i < min(len(level), step*4+9); i++ {
		if rise := level[i] - slices.Max(level[i-5:i]); rise > best {
			best, at = rise, i
		}
	}
	if at < 0 {
		return float64(step) * fineSeconds
	}
	return float64(at) * levelStep
}
