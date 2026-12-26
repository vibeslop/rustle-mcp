package acoustics

import (
	"math"
	"slices"
)

const (
	pulseSpan = 180
	pulseBins = 52
)

// Several contacts can fit inside a single reported strike. Listen for
// their individual attacks before the 10 ms spectrum smears them together.
// Differences over one and four samples favour sharp edges. The longer
// one keeps quieter contacts audible when most of the energy is lower.
func pulses(x []float32, rate, at int, o *Onset) ([]int, uint64) {
	start := (at - 20) * rate / 1000
	if start < 4 || start+pulseSpan*rate/1000 > len(x) {
		return nil, 0
	}
	var power, window [pulseSpan]float64
	pos := start
	for i := range power {
		end := start + (i+1)*rate/1000
		for ; pos < end; pos++ {
			d := float64(x[pos] - x[pos-1])
			v := float64(x[pos] - x[pos-4])
			power[i] += d*d + 0.5*v*v
		}
		if i >= 3 {
			window[i-3] = power[i-3] + power[i-2] + power[i-1] + power[i]
		}
	}
	peak := slices.Max(window[15:])
	if peak == 0 {
		return nil, 0
	}
	if times := contacts(power[:], window[:], peak, o); len(times) != 0 {
		return times, 0
	}
	// With too few clear contacts, mark where we could have heard one.
	// Check 4 ms windows just after each possible start. Allow
	// a level plateau but exclude a quiet stretch or a falling tail.
	var activity uint64
	for i := range pulseBins {
		for j := 19 + 3*i; j < 22+3*i; j++ {
			if 16*window[j] >= peak && window[j] >= window[j-5] {
				activity |= 1 << i
				break
			}
		}
	}
	return nil, activity
}

func contacts(power, window []float64, peak float64, o *Onset) []int {
	broad := spread(o.Print, 2)
	if broad {
		if times := swells(window[:len(window)-3], peak); len(times) != 0 {
			return times
		}
	}
	narrow := !broad && !spread(o.Foreground, 8)
	if narrow && !renewed(window, peak) {
		return nil
	}
	if times := pulseTimes(power, window, peak, 4); len(times) != 0 || broad {
		return times
	}

	// A ringing tail can fill the dip between contacts. Accept a
	// smaller rise only with enough quiet between peaks. In a few
	// narrow bands allow just 3 dB, but require a louder contact.
	active := window[15 : pulseSpan-3]
	var total float64
	for _, v := range active {
		total += v
	}
	mean := total / float64(len(active))
	if narrow && peak >= 3*mean {
		return pulseTimes(power, window, 1.5*peak, 2)
	}
	if peak >= 4*mean && 2*slices.Max(window[20+30:]) >= peak {
		return pulseTimes(power, window, peak, 3)
	}
	return nil
}

// Nearby resonances can beat together as a single strike fades.
// After 20 ms, look for a 4 ms window that rises above the mean
// of the previous 20 ms by more than a quarter of the peak.
func renewed(window []float64, peak float64) bool {
	for i := 20 + 20; i < len(window)-10; i++ {
		before := window[i-4] + window[i-8] + window[i-12] + window[i-16] + window[i-20]
		if window[i] > before/5+peak/4 {
			return true
		}
	}
	return false
}

// Broadband noise can pulse without any sharp contacts. Follow the
// centres of the loud stretches within 9 dB of the peak. Bridge dips
// shorter than a 4 ms window and disregard isolated spikes.
func swells(window []float64, peak float64) []int {
	var times [pulseSpan / 12]int
	n := 0
	for i := 11; i < len(window)-3; {
		if 8*window[i] < peak {
			i++
			continue
		}
		first, last := i, i
		for i++; i < len(window) && i-last <= 4; i++ {
			if 8*window[i] >= peak {
				last = i
			}
		}
		if last-first < 3 {
			continue
		}
		if n == 0 && first > 26 || last-first > 30 {
			return nil
		}
		mid := (first + last) / 2
		if n > 0 && mid-times[n-1] < 12 {
			continue
		}
		if n > 0 && mid-times[n-1] > 65 {
			return nil
		}
		times[n] = mid
		n++
	}
	if n < 3 || times[n-1]-times[0] < 65 {
		return nil
	}
	for i := n - 1; i >= 0; i-- {
		times[i] -= times[0]
	}
	return slices.Clone(times[:n])
}

func pulseTimes(power, window []float64, reference, minRise float64) []int {
	// A clear pulse normally rises 6 dB, falls at least 2 dB and comes within 9 dB
	// of the reference level. Keep weaker ones only to corroborate a clearer example.
	type pulse struct {
		at       int
		clear    bool
		strength float64
	}
	const apartMS = 9
	var hits [pulseSpan / apartMS]pulse
	n := 0
	for i := 10; i < len(window)-10; i++ {
		v := window[i]
		before, after := window[i-5], window[i+6]
		if 32*v < reference || v < 2*before || v <= 1.125*after {
			continue
		}
		rise := v / max(before, reference/1000)
		fall := v / max(after, reference/1000)
		h := pulse{i, 8*v >= reference && rise >= minRise && fall >= 1.6, rise * min(1, fall/2)}
		if n == 0 || i-hits[n-1].at >= apartMS {
			n++
		} else if prev := hits[n-1]; prev.clear && !h.clear || prev.clear == h.clear && prev.strength >= h.strength {
			continue
		}
		hits[n-1] = h
	}
	if n < 3 || hits[0].at > 30 || !hits[0].clear {
		return nil
	}
	var times [len(hits)]int
	clear, first, last, widest := 0, 0, 0, 0
	for i, h := range hits[:n] {
		pos := h.at
		for pos < h.at+3 && 10*power[pos] < window[h.at] {
			pos++
		}
		if i == 0 {
			first = pos
		}
		times[i] = pos - first
		if i > 0 {
			widest = max(widest, times[i]-dist(times[i-1], 0))
		}
		if h.clear {
			// Two contacts must share the first 40 ms of the print. Stop
			// using this cue when the ordinary strike detector can separate them.
			if clear == 1 && times[i] > 40 || times[i]-last >= apart {
				return nil
			}
			last = times[i]
			clear++
		} else {
			times[i] = -times[i]
		}
	}
	// Fast, sustained flutter can cross the edge of this window. A
	// shift of a millisecond can change the number of cycles we see.
	if clear < 3 || n >= 6 && widest <= 2*apartMS {
		return nil
	}
	return slices.Clone(times[:n])
}

// A shorter burst can ring like a longer one. Only rule it out when
// a clear contact would have landed in a quiet or fading stretch.
func differentPulses(a, b *Onset) bool {
	if len(a.Pulses) == 0 {
		a, b = b, a
	}
	if len(b.Pulses) != 0 {
		return !samePulses(a.Pulses, b.Pulses)
	}
	if b.Activity == 0 {
		return false
	}
	for _, dt := range a.Pulses {
		if dt <= 0 {
			continue
		}
		// Allow the same 2 ms of jitter and 4% speed variation.
		w := 2 + (dt+12)/25
		lo, hi := max(0, (dt-w+1)/3), min(pulseBins-1, (dt+w+1)/3)
		if hi >= lo && (b.Activity>>lo)&((1<<(hi-lo+1))-1) == 0 {
			return true
		}
	}
	return false
}

// All clear contacts in both sounds have to fit one small speed change.
// The first pulse can round half a millisecond either way. Allow 2 ms
// of jitter after one such shift. A faint contact can explain a clear
// one but can't substitute for three clear contacts shared by both.
func samePulses(a, b []int) bool {
	if min(len(a), len(b)) < 3 {
		return false
	}
	// Scale both clocks in opposite directions to keep this symmetric.
	covers := func(x, y []int, speed, shift int) bool {
		j, both := 0, 0
		for _, at := range x {
			if at < 0 {
				continue
			}
			t := at*(200-speed) - shift
			for j < len(y) && dist(y[j], 0)*(200+speed) < t-400 {
				j++
			}
			if j >= len(y) || dist(y[j], 0)*(200+speed) > t+400 {
				return false
			}
			if y[j] >= 0 {
				both++
			}
			j++
		}
		return both >= 3
	}
	for _, shift := range [...]int{0, -100, 100} {
		for speed := -4; speed <= 4; speed++ {
			if covers(a, b, speed, shift) && covers(b, a, -speed, -shift) {
				return true
			}
		}
	}
	return false
}

// A shared reflection can give different sources the same spacing.
// Compare the strongest bands across the first 100 ms as well, allowing
// a single band of shift for a change in speed.
func samePulseSound(a, b Onset) bool {
	if len(a.Print) != 3*noiseBands || len(b.Print) != len(a.Print) {
		return false
	}
	profile := func(o Onset) (p [noiseBands]float64) {
		for i := range p {
			level := max(o.Print[i], o.Print[i+noiseBands])
			p[i] = math.Exp2(float64(level) / (6 * printUnitsPerDB))
		}
		return p
	}
	x, y := profile(a), profile(b)
	var xx, yy, xy, up, down float64
	for i := range x {
		xx += x[i] * x[i]
		yy += y[i] * y[i]
		xy += x[i] * y[i]
		if i > 0 {
			up += x[i] * y[i-1]
			down += x[i-1] * y[i]
		}
	}
	return max(xy, up, down) >= sameEnergy*math.Sqrt(xx*yy)
}
