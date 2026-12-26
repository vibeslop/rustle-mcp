package acoustics

import "math"

// Place is where a sound sits between the speakers, from -1 (left) to 1 (right). It is what
// the mix says: a single microphone recorded to two channels puts everything at 0.
//
// Only what the sound added counts: the power of each band and channel just after start,
// less what was there just before. So a bark on the left is placed on the left while music
// plays in the middle. It is false for mono, and when the sound added too little to tell.
func (a *Audio) Place(start, end float64) (float64, bool) {
	if len(a.Channels) != 2 {
		return 0, false
	}
	// 200 ms hold an attack; the 100 ms before stop short of it, for a start slightly late.
	after := min(0.2, end-start)
	if after < 0.02 {
		return 0, false
	}
	before := a.cut(max(0, start-0.13), start-0.03)
	during := a.cut(start, start+after)
	if during.length() == 0 {
		return 0, false
	}
	power := func(x []float32) []float64 {
		var out []float64
		for _, band := range bands(x, a.Rate) {
			sum := 0.0
			for _, v := range band {
				sum += v
			}
			out = append(out, sum/float64(max(1, len(band))))
		}
		return out
	}
	left, right := power(during.Channels[0]), power(during.Channels[1])
	wasLeft, wasRight := make([]float64, len(left)), make([]float64, len(left))
	if before.length() > a.Rate/50 {
		wasLeft, wasRight = power(before.Channels[0]), power(before.Channels[1])
	}
	// Each band votes with what it gained, if that is three times what was there: a smaller
	// gain may be another sound's own movement.
	place := func(l, r float64) float64 { return 4/math.Pi*math.Atan2(math.Sqrt(r), math.Sqrt(l)) - 1 }
	var l, r float64
	low, high := 1.0, -1.0
	for b := range left {
		gainLeft, gainRight := max(0, left[b]-wasLeft[b]), max(0, right[b]-wasRight[b])
		if gainLeft+gainRight > 3*(wasLeft[b]+wasRight[b])+1e-8 {
			l += gainLeft
			r += gainRight
			// Bands with a tenth of the loudest one's gain or less can't move the result.
			if p := place(gainLeft, gainRight); gainLeft+gainRight > 0.1*(l+r) {
				low, high = min(low, p), max(high, p)
			}
		}
	}
	// Bands that disagree are two sounds beginning at once in different places.
	if l+r == 0 || high-low > 0.5 {
		return 0, false
	}
	return place(l, r), true
}
