// Package acoustics measures what a recogniser can't: when a sound struck to a few
// milliseconds, how loud it is on the broadcast scale, where it sits between left and
// right, its pitch, and how often it struck. Everything is computed from the samples, and a
// measurement that isn't dependable in the audio at hand is left out rather than estimated.
// Tempo and key were tried and dropped: a tempo reading safe from being wrong by half again
// answered for two real songs in eight.
package acoustics

import (
	"math"
	"math/cmplx"
)

// Audio is decoded sound: one slice per channel, all of one length, samples from -1 to 1.
// Any rate from 8 kHz works; 16 kHz is enough for everything here. Where a sound sits needs
// two channels.
type Audio struct {
	Rate     int
	Channels [][]float32

	// Mix can point at the recogniser's existing mix, or be left nil.
	// Mono inputs need no copy. Keep the samples immutable.
	Mix []float32

	// followed keeps what lines found, which several measurements start from.
	followed *followed
}

func (a *Audio) length() int {
	if len(a.Channels) == 0 {
		return 0
	}
	return len(a.Channels[0])
}

// Seconds is how long it is.
func (a *Audio) Seconds() float64 { return float64(a.length()) / float64(a.Rate) }

// cut is the samples of [start, end) seconds, clamped to the audio.
func (a *Audio) cut(start, end float64) *Audio {
	n := a.length()
	from := min(max(0, int(math.Round(start*float64(a.Rate)))), n)
	to := min(max(from, int(math.Round(end*float64(a.Rate)))), n)
	part := &Audio{Rate: a.Rate}
	if a.Mix != nil {
		part.Mix = a.Mix[from:to:to]
	}
	for _, c := range a.Channels {
		part.Channels = append(part.Channels, c[from:to])
	}
	return part
}

func (a *Audio) mono() []float32 {
	if len(a.Channels) == 1 {
		return a.Channels[0]
	}
	if a.Mix == nil {
		a.Mix = Mono(a.Channels, a.Rate)
	}
	return a.Mix
}

// Mono is the common input to recognition and acoustic measurements.
// Preserve a sound whose two channels would cancel in the average.
func Mono(channels [][]float32, rate int) []float32 {
	if len(channels) == 0 {
		return nil
	}
	if len(channels) == 1 {
		return channels[0]
	}
	out := make([]float32, len(channels[0]))
	if len(channels) != 2 {
		for _, c := range channels {
			for i, x := range c {
				out[i] += x / float32(len(channels))
			}
		}
		return out
	}
	left, right := channels[0], channels[1]
	// When the mid signal is over 18 dB below the side, crossfade to
	// the left channel. Interpolate between window centres to avoid clicks.
	step := max(1, rate/100)
	start, previous := 0, float32(0)
	for lo := 0; lo < len(out); lo += step {
		hi := min(lo+step, len(out))
		var mid, side float64
		for i := lo; i < hi; i++ {
			m, d := left[i]+right[i], left[i]-right[i]
			out[i] = .5 * m
			mid += float64(m) * float64(m)
			side += float64(d) * float64(d)
		}
		weight := float32(0)
		if side > 64*mid {
			weight = float32(min(1, 2-128*mid/side))
		}
		if lo == 0 {
			previous = weight
		}
		end := (lo + hi) / 2
		if hi == len(out) {
			end = hi
		}
		if end > start && (previous > 0 || weight > 0) {
			change := (weight - previous) / float32(end-start)
			for i := start; i < end; i++ {
				w := previous + float32(float32(i-start)*change)
				out[i] += float32(w * (left[i] - out[i]))
			}
		}
		start, previous = end, weight
	}
	return out
}

// biquad is a second-order filter section with its state.
type biquad struct{ b0, b1, b2, a1, a2, z1, z2 float64 }

func (f *biquad) step(x float64) float64 {
	y := float64(f.b0*x) + f.z1
	f.z1 = float64(f.b1*x) - float64(f.a1*y) + f.z2
	f.z2 = float64(f.b2*x) - float64(f.a2*y)
	return y
}

// pass is a Butterworth low- or high-pass at hz.
func pass(high bool, hz, rate float64) biquad {
	k := math.Tan(math.Pi * hz / rate)
	norm := 1 / (1 + math.Sqrt2*k + k*k)
	f := biquad{a1: 2 * (k*k - 1) * norm, a2: (1 - math.Sqrt2*k + k*k) * norm}
	if high {
		f.b0, f.b1, f.b2 = norm, -2*norm, norm
	} else {
		f.b0, f.b1, f.b2 = k*k*norm, 2*k*k*norm, k*k*norm
	}
	return f
}

// fft is an in-place radix-2 transform; len(x) must be a power of two.
func fft(x []complex128) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		turn := cmplx.Rect(1, -2*math.Pi/float64(size))
		for i := 0; i < n; i += size {
			w := complex(1, 0)
			for k := i; k < i+size/2; k++ {
				u, v := x[k], x[k+size/2]*w
				x[k], x[k+size/2] = u+v, u-v
				w *= turn
			}
		}
	}
}

func decibels(power float64) float64 { return 10 * math.Log10(power+1e-12) }
