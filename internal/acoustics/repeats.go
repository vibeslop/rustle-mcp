package acoustics

import (
	"math"
	"slices"
)

// Group is one sound struck several times.
type Group struct {
	At []float64
	// Every is the time between strikes when they are evenly spaced, else 0.
	Every float64
}

// Repeats sorts strikes into groups that sound alike, two or more to a group: five knocks
// and three claps, not eight sudden sounds.
func (a *Audio) Repeats(strikes []Strike) []Group {
	if len(strikes) < 2 {
		return nil
	}
	x := a.mono()
	type kind struct {
		print []float64
		at    []float64
	}
	var kinds []*kind
	for _, s := range strikes {
		p := fingerprint(x, a.Rate, s.At)
		if p == nil {
			continue
		}
		var match *kind
		best := 0.88
		for _, k := range kinds {
			if c := alike(p, k.print); c > best {
				best, match = c, k
			}
		}
		if match == nil {
			kinds = append(kinds, &kind{p, []float64{s.At}})
			continue
		}
		// The group's print follows its members.
		for i, v := range p {
			match.print[i] += (v - match.print[i]) / float64(len(match.at)+1)
		}
		match.at = append(match.at, s.At)
	}
	var out []Group
	for _, k := range kinds {
		if len(k.at) < 2 {
			continue
		}
		g := Group{At: k.at}
		if len(k.at) >= 3 {
			gaps := make([]float64, len(k.at)-1)
			for i := range gaps {
				gaps[i] = k.at[i+1] - k.at[i]
			}
			sorted := slices.Sorted(slices.Values(gaps))
			middle := sorted[len(sorted)/2]
			if sorted[0] > 0.88*middle && sorted[len(sorted)-1] < 1.12*middle {
				g.Every = (k.at[len(k.at)-1] - k.at[0]) / float64(len(gaps))
			}
		}
		out = append(out, g)
	}
	return out
}

// fingerprint is the spectrum of the 96 ms after a strike, in thirds of an octave and three
// slices of time, less what was already sounding. Nil too close to the end.
func fingerprint(x []float32, rate int, at float64) []float64 {
	size := 1
	for size < rate*32/1000 {
		size <<= 1
	}
	from := int(at * float64(rate))
	slice := rate * 32 / 1000
	if from < 0 || from+2*slice+size > len(x) {
		return nil
	}
	spectrum := func(from int) []float64 {
		buffer := make([]complex128, size)
		for i := range buffer {
			if from+i >= 0 && from+i < len(x) {
				buffer[i] = complex(float64(x[from+i])*(0.5-0.5*math.Cos(2*math.Pi*float64(i)/float64(size))), 0)
			}
		}
		fft(buffer)
		var out []float64
		for hz := 200.0; hz*1.26 < 0.5*float64(rate) && hz < 8000; hz *= 1.26 {
			low, high := int(hz*float64(size)/float64(rate)), int(hz*1.26*float64(size)/float64(rate))
			sum := 0.0
			for _, v := range buffer[low : max(low, high)+1] {
				sum += real(v)*real(v) + imag(v)*imag(v)
			}
			out = append(out, sum/float64(max(1, high-low+1)))
		}
		return out
	}
	before := spectrum(from - size - rate/200)
	var out []float64
	peak := 0.0
	for t := range 3 {
		for b, v := range spectrum(from + t*slice) {
			gain := max(0, v-1.5*before[b])
			out = append(out, gain)
			peak = max(peak, gain)
		}
	}
	if peak == 0 {
		return nil
	}
	// Decibels under the peak, down to 30, so that loudness doesn't matter but shape does.
	for i, v := range out {
		out[i] = max(0, 30+decibels(v/peak))
	}
	return out
}

func alike(a, b []float64) float64 {
	if len(a) != len(b) {
		return 0
	}
	var ab, aa, bb float64
	for i := range a {
		ab += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}
