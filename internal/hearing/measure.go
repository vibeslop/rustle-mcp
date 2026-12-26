package hearing

import (
	"cmp"
	"math"
	"slices"
)

// Measurements come straight from the samples, so unlike the model's labels they are facts:
// how loud, when silent, and when something struck.

const (
	// levelStep is the seconds between level readings.
	levelStep = 0.01
	quietest  = -100.0
	// silentBelow is the level (dBFS) that counts as silence, room tone included: speech
	// sits near -25, a quiet room recorded with a phone near -60.
	silentBelow = -55.0
	minSilence  = 1.0
)

// Span is a stretch of time in seconds.
type Span struct{ Start, End float64 }

// Step is a lasting change in loudness.
type Step struct{ At, From, To float64 }

// Hit is a sudden sound: a clap, a knock, a cut in the music. Rise is how far the level
// jumped, in dB.
type Hit struct{ At, Rise float64 }

// levels is the RMS level in dBFS of every 10 ms of pcm.
func levels(pcm []float32) []float64 {
	const size = Rate / 100
	out := make([]float64, (len(pcm)+size-1)/size)
	for i := range out {
		part := pcm[i*size : min(len(pcm), (i+1)*size)]
		sum := 0.0
		for _, v := range part {
			sum += float64(v) * float64(v)
		}
		out[i] = decibels(sum / float64(len(part)))
	}
	return out
}

func decibels(power float64) float64 { return max(quietest, 10*math.Log10(power+1e-12)) }

// average is the level of a stretch: the mean of its power, not of its decibels.
func average(level []float64) float64 {
	if len(level) == 0 {
		return quietest
	}
	sum := 0.0
	for _, v := range level {
		sum += math.Pow(10, v/10)
	}
	return decibels(sum / float64(len(level)))
}

// silences are the stretches of at least minSilence below silentBelow. A click shorter
// than 30 ms doesn't end one.
func silences(level []float64) []Span {
	var out []Span
	start, loud := -1, 0
	end := func(at int) {
		if start >= 0 && float64(at-start)*levelStep >= minSilence {
			out = append(out, Span{float64(start) * levelStep, float64(at) * levelStep})
		}
		start = -1
	}
	for i, v := range level {
		if v < silentBelow {
			if start < 0 {
				start = i
			}
			loud = 0
			continue
		}
		if loud++; loud >= 3 {
			end(i - loud + 1)
		}
	}
	end(len(level) - loud)
	return out
}

// maxSteps is how many changes in loudness are worth reporting; the largest are kept.
const maxSteps = 4

// steps are the places where the three seconds before and after differ by 12 dB or more,
// at the sharpest point. Silence is reported as silence, not as a step.
func steps(level []float64) []Step {
	const reach = 300
	// Prefix sums of power make each comparison constant time.
	sum := make([]float64, len(level)+1)
	for i, v := range level {
		sum[i+1] = sum[i] + math.Pow(10, v/10)
	}
	mean := func(a, b int) float64 { return decibels((sum[b] - sum[a]) / float64(b-a)) }
	// One loud moment, or a pause between words, isn't a lasting change: the halves of
	// each side must agree.
	steady := func(a, b int) bool { return math.Abs(mean(a, (a+b)/2)-mean((a+b)/2, b)) <= 6 }
	var out []Step
	for i := reach; i+reach <= len(level); i++ {
		s := Step{float64(i) * levelStep, mean(i-reach, i), mean(i, i+reach)}
		if s.size() < 12 || s.From < silentBelow || s.To < silentBelow || !steady(i-reach, i) || !steady(i, i+reach) {
			continue
		}
		if k := len(out) - 1; k >= 0 && s.At-out[k].At < reach*levelStep {
			if s.size() > out[k].size() {
				out[k] = s
			}
			continue
		}
		out = append(out, s)
	}
	if len(out) > maxSteps {
		slices.SortFunc(out, func(a, b Step) int { return cmp.Compare(b.size(), a.size()) })
		out = out[:maxSteps]
		slices.SortFunc(out, func(a, b Step) int { return cmp.Compare(a.At, b.At) })
	}
	return out
}

func (s Step) size() float64 { return math.Abs(s.To - s.From) }

// hits are the sudden sounds: the level rises at least 15 dB above the 150 ms before,
// within 20 ms, to something plainly audible. The first 150 ms have nothing to rise from.
func hits(level []float64) []Hit {
	const before = 15
	var out []Hit
	last := -before
	for i := before; i < len(level); i++ {
		peak := level[i]
		if i+1 < len(level) {
			peak = max(peak, level[i+1])
		}
		if peak < -45 || i-last < 8 {
			continue
		}
		background := level[i-before : i]
		loudest := max(slices.Max(background), silentBelow-10)
		if rise := peak - loudest; rise >= 15 {
			out = append(out, Hit{float64(i) * levelStep, rise})
			last = i
		}
	}
	return out
}
