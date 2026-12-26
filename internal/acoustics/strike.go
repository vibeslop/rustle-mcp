package acoustics

import "math"

// Strike is a sudden sound: an impact, a clap, a note's attack.
type Strike struct {
	// At is when it began, in seconds.
	At float64
	// Rise is how far it stood out of the 60 ms before, in dB, in the band where it stood
	// out most.
	Rise float64
}

const (
	// step is the resolution strikes are looked for at, in seconds.
	step = 0.001
	// lookBack is how far back the background is taken from. Its loudest moment counts, so
	// that the beating of a low tone or the grain of noise isn't an attack.
	lookBack = 60
	// apart is the least time between two strikes, in steps.
	apart = 50
	// stands is the rise, in dB, that makes a strike.
	stands = 12
	// faint is the level (dBFS) below which nothing counts.
	faint = -60
)

// bands is the power of every millisecond in four frequency bands. A door slam under music
// shows in the lowest and a click over speech in the highest, where the total shows neither.
func bands(x []float32, rate int) [][]float64 {
	r := float64(rate)
	edges := [...]float64{300, 1200, 4000}
	per := r * step
	count := int(float64(len(x)) / per)
	// Filter the four bands together. Each follows its own previous
	// sample, so work on the other bands can proceed in the meantime.
	var low, high [len(edges)]biquad
	used := 1
	for i, edge := range edges {
		if edge >= .45*r {
			low[i].b0 = 1 // the last available band needs no low-pass filter
			break
		}
		low[i], high[i] = pass(false, edge, r), pass(true, edge, r)
		used++
	}
	out := make([][]float64, used)
	for i := range out {
		out[i] = make([]float64, count)
	}
	at := 0
	for i := range count {
		end := min(len(x), int(float64(i+1)*per))
		var sum [len(edges) + 1]float64
		for _, sample := range x[at:end] {
			v := float64(sample)
			a, b := low[0].step(v), low[1].step(high[0].step(v))
			c, d := low[2].step(high[1].step(v)), high[2].step(v)
			sum[0] += a * a
			sum[1] += b * b
			sum[2] += c * c
			sum[3] += d * d
		}
		for j, p := range out {
			p[i] = sum[j] / float64(max(1, end-at))
		}
		at = end
	}
	return out
}

// smooth averages each value with the two after it: 3 ms from an attack on.
func smooth(out, p []float64) {
	for i := range p {
		sum, n := 0.0, 0
		for j := i; j < min(len(p), i+3); j++ {
			sum += p[j]
			n++
		}
		out[i] = sum / float64(n)
	}
}

// Strikes finds the sudden sounds, in order.
func (a *Audio) Strikes() []Strike { return strikes(bands(a.mono(), a.Rate)) }

func strikes(power [][]float64) []Strike {
	if len(power) == 0 {
		return nil
	}
	n := len(power[0])
	rise := make([]float64, n)
	which := make([]int8, n)
	floor := math.Pow(10, faint/10.0)
	s := make([]float64, n)
	coarse := math.Pow(10, (stands-1)/10.0)
	for b, p := range power {
		smooth(s, p)
		// The loudest of the last lookBack steps, kept as a queue of falling values.
		var queue []int
		for i := range s {
			if j := i - 4; j >= 0 {
				for len(queue) > 0 && s[queue[len(queue)-1]] <= s[j] {
					queue = queue[:len(queue)-1]
				}
				queue = append(queue, j)
			}
			for len(queue) > 0 && queue[0] < i-lookBack {
				queue = queue[1:]
			}
			// The first moments have no background to stand out of.
			if len(queue) == 0 || i < lookBack/2 || s[i] < floor {
				continue
			}
			// Only rises large enough for a strike affect the output.
			// Leave a full dB for rounding before evaluating both logs.
			prior := max(s[queue[0]], floor/10)
			if s[i] < coarse*prior {
				continue
			}
			if r := decibels(s[i]) - decibels(prior); r > rise[i] {
				rise[i], which[i] = r, int8(b)
			}
		}
	}
	var out []Strike
	for i := 0; i < n; i++ {
		if rise[i] < stands {
			continue
		}
		// The attack is where it rises most within the next 30 ms ...
		best := i
		for j := i; j < min(n, i+30); j++ {
			if rise[j] > rise[best] {
				best = j
			}
		}
		// ... and began at the first millisecond holding a tenth of that peak.
		p := power[which[best]]
		peak := 0.0
		for j := max(0, i-2); j < min(n, best+4); j++ {
			peak = max(peak, p[j])
		}
		begin := max(0, i-2)
		for begin < best && p[begin] < 0.1*peak {
			begin++
		}
		if len(out) == 0 || float64(begin)*step-out[len(out)-1].At >= apart*step {
			out = append(out, Strike{At: float64(begin) * step, Rise: rise[best]})
		}
		i = best + apart/2
	}
	return out
}

// Attack is the strike nearest to at, within reach seconds; false when there is none. It
// turns a recogniser's start, good to some 30 ms, into the moment itself.
func Attack(strikes []Strike, at, reach float64) (float64, bool) {
	best, found := reach, false
	when := at
	for _, s := range strikes {
		if d := math.Abs(s.At - at); d <= best {
			best, when, found = d, s.At, true
		}
	}
	return when, found
}
