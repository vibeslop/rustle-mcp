package acoustics

import "math"

// quietest is the loudness of silence, in LUFS.
const quietest = -70.0

// weighted is a channel through BS.1770's K-weighting, which follows how loud the ear finds
// each frequency: a shelf for the head and a high-pass. The coefficients are derived for the
// rate at hand; at 48 kHz they are the standard's own.
func weighted(x []float32, rate float64) []float64 {
	k := math.Tan(math.Pi * 1681.974450955533 / rate)
	q, vh := 0.7071752369554196, math.Pow(10, 3.999843853973347/20)
	vb := math.Pow(vh, 0.4996667741545416)
	a0 := 1 + k/q + k*k
	shelf := biquad{b0: (vh + vb*k/q + k*k) / a0, b1: 2 * (k*k - vh) / a0, b2: (vh - vb*k/q + k*k) / a0, a1: 2 * (k*k - 1) / a0, a2: (1 - k/q + k*k) / a0}
	k = math.Tan(math.Pi * 38.13547087602444 / rate)
	q = 0.5003270373238773
	a0 = 1 + k/q + k*k
	cut := biquad{b0: 1, b1: -2, b2: 1, a1: 2 * (k*k - 1) / a0, a2: (1 - k/q + k*k) / a0}
	out := make([]float64, len(x))
	for i, v := range x {
		out[i] = cut.step(shelf.step(float64(v)))
	}
	return out
}

// Loudness is how loud the audio is in LUFS, the scale of broadcasters and streaming
// services (ITU-R BS.1770, with its gates, so pauses don't count). Audio under 0.4 s is
// measured whole. Speech in a finished video sits near -16; 10 LU sound about twice as loud.
func (a *Audio) Loudness() float64 {
	n := a.length()
	if n == 0 {
		return quietest
	}
	power := make([]float64, n+1)
	for _, c := range a.Channels {
		for i, v := range weighted(c, float64(a.Rate)) {
			power[i+1] += v * v
		}
	}
	for i := range n {
		power[i+1] += power[i]
	}
	scale := func(p float64) float64 { return max(quietest, -0.691+decibels(p)) }
	size := min(n, a.Rate*2/5)
	var blocks []float64
	for at := 0; at+size <= n; at += max(1, size/4) {
		blocks = append(blocks, (power[at+size]-power[at])/float64(size))
	}
	gated := func(above float64) float64 {
		sum, count := 0.0, 0
		for _, b := range blocks {
			if scale(b) > above {
				sum += b
				count++
			}
		}
		if count == 0 {
			return 0
		}
		return sum / float64(count)
	}
	return scale(gated(scale(gated(quietest)) - 10))
}
