package acoustics

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Stretch is a while in which something is heard that wasn't before.
type Stretch struct {
	Start, End float64
}

const (
	// moment is the resolution stretches are looked for at, in seconds.
	moment = 0.05
	// stretchAbove is how far, in dB, a band rises over its usual level.
	stretchAbove = 12
	// stretchFaint is the level in dBFS below which nobody would ask what it was.
	stretchFaint = -48
	// stretchLeast is the shortest, in seconds: a shorter one is a strike.
	stretchLeast = 0.5
)

// Within clips a sustained sound to a request. A tiny tail on a seek
// isn't a new sustained sound.
func (s Stretch) Within(start, end float64) (Stretch, bool) {
	part := Stretch{Start: max(start, s.Start) - start, End: min(end, s.End) - start}
	return part, part.End-part.Start+1e-9 >= stretchLeast
}

// Stretches are the whiles that stand out of what is usual around them, whatever they are.
func (a *Audio) Stretches() []Stretch {
	return stretches(bands(a.mono(), a.Rate))
}

// Scan finds sudden and sustained sounds in the same four filtered
// bands. The millisecond powers can be discarded after this pass.
func (a *Audio) Scan() ([]Strike, []Stretch) {
	power := bands(a.mono(), a.Rate)
	return strikes(power), stretches(power)
}

func stretches(power [][]float64) []Stretch {
	if len(power) == 0 {
		return nil
	}
	per := int(moment / step)
	n := len(power[0]) / per
	on := make([]bool, n)
	for _, p := range power {
		level := make([]float64, n)
		for i := range level {
			sum := 0.0
			for _, v := range p[i*per : (i+1)*per] {
				sum += v
			}
			level[i] = decibels(sum / float64(per))
		}
		// The usual is the quietest fifth of the ten seconds on either side, taken anew each second.
		const reach, renew = int(10 / moment), int(1 / moment)
		var usual float64
		var near []float64
		for i, v := range level {
			if i%renew == 0 {
				near = append(near[:0], level[max(0, i-reach):min(n, i+reach)]...)
				slices.Sort(near)
				usual = near[len(near)/5]
			}
			on[i] = on[i] || v > stretchFaint && v > usual+stretchAbove
		}
	}
	var out []Stretch
	for i := 0; i < n; i++ {
		if !on[i] {
			continue
		}
		first, last := i, i
		for ; i < n && i-last <= int(0.3/moment); i++ {
			if on[i] {
				last = i
			}
		}
		if s := (Stretch{float64(first) * moment, float64(last+1) * moment}); s.End-s.Start >= stretchLeast {
			out = append(out, s)
		}
	}
	return out
}

// Texture says how a sound without a pitch sounds, for one nobody could name: where in the
// spectrum it is, whether it throbs, and how it comes and goes.
func (a *Audio) Texture(start, end float64) string {
	part := a.cut(start, end)
	x := part.mono()
	const size = 1024
	if len(x) < size {
		return "short sound"
	}
	// The spectrum over at most 60 windows, less what sounded before it began.
	spectrum := func(x []float32) []float64 {
		sum := make([]float64, size/2)
		buffer := make([]complex128, size)
		hop := max(size/2, (len(x)-size)/60)
		for at := 0; at+size <= len(x); at += hop {
			for i := range buffer {
				buffer[i] = complex(float64(x[at+i])*(0.5-0.5*math.Cos(2*math.Pi*float64(i)/size)), 0)
			}
			fft(buffer)
			for k := range sum {
				sum[k] += real(buffer[k])*real(buffer[k]) + imag(buffer[k])*imag(buffer[k])
			}
		}
		for k := range sum {
			sum[k] /= float64((len(x)-size)/hop + 1)
		}
		return sum
	}
	power := spectrum(x)
	if before := a.cut(start-0.6, start-0.05).mono(); len(before) >= size {
		for k, v := range spectrum(before) {
			power[k] = max(0, power[k]-v)
		}
	}
	total := 0.0
	for _, v := range power[1:] {
		total += v
	}
	below := func(hz float64) float64 {
		sum := 0.0
		for _, v := range power[1:min(len(power), int(hz*size/float64(a.Rate))+1)] {
			sum += v
		}
		return sum / max(total, 1e-12)
	}
	var said []string
	switch {
	case below(300) > 0.8:
		said = append(said, "low rumble")
	case below(3000) < 0.3:
		said = append(said, "hiss")
	case below(1200) > 0.8:
		said = append(said, "dull noise")
	case below(1200) < 0.3:
		said = append(said, "bright noise")
	default:
		said = append(said, "noise")
	}
	// The level every 10 ms.
	per := a.Rate / 100
	level := make([]float64, len(x)/per)
	for i := range level {
		for _, v := range x[i*per : (i+1)*per] {
			level[i] += float64(v) * float64(v) / float64(per)
		}
	}
	if pace := throb(level); pace > 0 {
		said = append(said, fmt.Sprintf("throbbing %.0f/s", pace))
	}
	third := len(level) / 3
	mean := func(p []float64) float64 {
		sum := 0.0
		for _, v := range p {
			sum += v
		}
		return decibels(sum / float64(max(1, len(p))))
	}
	switch first, middle, last := mean(level[:third]), mean(level[third:2*third]), mean(level[2*third:]); {
	case first-last > 9 && first >= middle-1:
		said = append(said, "dying away")
	case last-first > 9 && last >= middle-1:
		said = append(said, "growing")
	case middle-first > 6 && middle-last > 6:
		said = append(said, "passing")
	}
	return strings.Join(said, " ")
}

// throb is how many times a second the level swells, from 2 to 25, when it does so evenly:
// a helicopter, an idling engine, a snore. 0 otherwise.
func throb(level []float64) float64 {
	depth, even, pace := throbs(level)
	// Less than 1.5 dB nobody hears.
	if depth < 1.5 || even < 0.4 {
		return 0
	}
	return pace
}

// throbs is how deep the level's swells are, in dB, how evenly they come, from 0 to 1, and
// how many a second.
func throbs(level []float64) (depth, even, pace float64) {
	const slowest, fastest = 50, 4
	if len(level) < 4*fastest {
		return 0, 0, 0
	}
	// Less its own slow course, so that a fade is no throb.
	flat := make([]float64, len(level))
	power := 0.0
	for i := range level {
		sum := 0.0
		from, to := max(0, i-slowest/2), min(len(level), i+slowest/2+1)
		for _, v := range level[from:to] {
			sum += decibels(v)
		}
		flat[i] = decibels(level[i]) - sum/float64(to-from)
		power += flat[i] * flat[i]
	}
	if power == 0 {
		return 0, 0, 0
	}
	at := func(lag int) float64 {
		s := 0.0
		for i := lag; i < len(flat); i++ {
			s += flat[i] * flat[i-lag]
		}
		return s / power * float64(len(flat)) / float64(len(flat)-lag)
	}
	for lag := fastest; lag <= min(slowest, len(flat)/4); lag++ {
		if c := at(lag); c > even && c >= at(lag-1) && c >= at(lag+1) && at(2*lag) > c/2 {
			// Twice the time between swells fits as well: only a clearly better one replaces it.
			if pace == 0 || c > even+0.1 {
				even, pace = c, 100/float64(lag)
			}
		}
	}
	return math.Sqrt(power / float64(len(flat))), even, pace
}

// Colour is "dull" or "sharp" for a sudden sound that is mostly low or mostly high, a thud or
// a click, and "" for one in between.
func (a *Audio) Colour(at float64) string {
	x := a.cut(at, at+0.064).mono()
	const size = 1024
	buffer := make([]complex128, size)
	for i := range min(size, len(x)) {
		buffer[i] = complex(float64(x[i]), 0)
	}
	fft(buffer)
	low, high, total := 0.0, 0.0, 1e-12
	for k := 1; k < size/2; k++ {
		v := real(buffer[k])*real(buffer[k]) + imag(buffer[k])*imag(buffer[k])
		total += v
		switch hz := float64(k*a.Rate) / size; {
		case hz < 500:
			low += v
		case hz > 2500:
			high += v
		}
	}
	switch {
	case low > 0.7*total:
		return "dull"
	case high > 0.6*total:
		return "sharp"
	}
	return ""
}

// Audible is whether anything louder than a quiet room's noise is there at all.
func (a *Audio) Audible() bool {
	sum := 0.0
	for _, v := range a.mono() {
		sum += float64(v) * float64(v)
	}
	return decibels(sum/float64(max(1, a.length()))) > stretchFaint
}
