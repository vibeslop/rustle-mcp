package acoustics

import (
	"math"
	"slices"
)

// Compare the first clear peaks with the two frames before the attack.
// A steady fan or a held note is evidence about the room, not the impact.
func newResonances(heard [][]peak, start int) (attack, ringing []uint16) {
	if start < 4 || start+1 >= len(heard) {
		return nil, nil
	}
	row := heard[start+1]
	// Empty means there was enough context to rule out distinct peaks.
	attack = []uint16{}
next:
	for _, p := range row {
		if p.level < row[0].level-24 {
			break
		}
		for _, j := range []int{start - 4, start - 2} {
			for _, q := range heard[j] {
				if q.level <= p.level-10 {
					break
				}
				if math.Abs(p.hz-q.hz) < max(30, p.hz/40) {
					continue next
				}
			}
		}
		hz := uint16(math.Round(p.hz))
		if p.level >= row[0].level-10 {
			attack = append(attack, hz)
		}
		if start+2 < len(heard) && len(ringing) < 9 {
			if _, ok := toneLevel(heard[start+2], p.hz); ok {
				ringing = append(ringing, hz)
			}
		}
	}
	slices.Sort(attack)
	slices.Sort(ringing)
	return attack, ringing
}

// A clear resonance may ring more quietly on the next impact. Follow a peak
// while it stays near the same frequency, irrespective of how loud it is.
func toneLevel(row []peak, hz float64) (float64, bool) {
	for _, p := range row {
		if math.Abs(p.hz-hz) <= max(16, hz*.012) {
			return p.level, true
		}
	}
	return 0, false
}

// A tone that fades at a steady rate in dB is a useful way to tell two
// otherwise similar sounds apart. Measure from 40 to 120 ms, beyond the
// window containing the initial impact. A bend or a hidden tail means unknown.
func fading(heard [][]peak, start int, attack []uint16) []byte {
	if len(attack) == 0 || start+6 >= len(heard) {
		return nil
	}
	var result []byte
	for i, f := range attack {
		hz := float64(f)
		initial, ok := toneLevel(heard[start+2], hz)
		if !ok {
			continue
		}
		end, ok := toneLevel(heard[start+6], hz)
		drop := initial - end
		if !ok || drop <= 1 {
			continue
		}
		for j := 1; j < 4; j++ {
			mid, present := toneLevel(heard[start+2+j], hz)
			if !present || math.Abs((mid-initial)+drop*float64(j)/4) > 1.5 {
				ok = false
				break
			}
		}
		if ok {
			if result == nil {
				result = make([]byte, len(attack))
			}
			result[i] = byte(min(255, math.Round(drop*2)))
		}
	}
	return result
}

// Compare sets of new, sustained peaks. A varying strike can excite them
// in a different order. A small change in speed moves them all by the same
// proportion. Require a common shift instead of tuning each peak separately.
func sameResonances(a, b []uint16) bool {
	// Use the fuller measurement. Four shared peaks cannot, on
	// their own, account for a sound with seven clear resonances.
	needed := max(3, (2*max(len(a), len(b))+1)/3)
	// Many unrelated impacts share two or three loud tones. When
	// there are enough peaks to test a fourth, insist on it.
	if len(a)+len(b) >= 8 {
		needed = max(needed, 4)
	}
	if min(len(a), len(b)) < needed {
		return false
	}
	return alignedPeaks(a, b, needed)
}

func alignedPeaks(a, b []uint16, needed int) bool {
	// Cross-multiply to keep the 6 Hz or 0.8% tolerance the same
	// whichever recording came first.
	fits := func(num, den int64) bool {
		i, j, count := 0, 0, 0
		for count+min(len(a)-i, len(b)-j) >= needed {
			x, y := int64(a[i])*den, int64(b[j])*num
			if max(x-y, y-x) <= max(6*max(num, den), min(x, y)/125) {
				count++
				if count >= needed {
					return true
				}
				i++
				j++
			} else if x < y {
				i++
			} else {
				j++
			}
		}
		return false
	}
	if fits(1, 1) {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			if x != y && 25*dist(int(x), int(y)) <= int(min(x, y)) && fits(int64(x), int64(y)) {
				return true
			}
		}
	}
	return false
}

// A changing pitch can cross the tolerance of a stationary tone.
// Check whether one frequency ratio explains both the leading tone
// and its companions at 40 and 100 ms. Require motion in both sounds.
func movingPeaks(a, b *Onset) bool {
	x, y := a.Peaks, b.Peaks
	if len(x) != 6 || len(y) != 6 || len(a.Glide) == 0 || len(b.Glide) == 0 {
		return false
	}
	f, g := int(x[0]), int(y[0])
	if min(f, g) < 100 || dist(f, g)*16 > min(f, g) {
		return false
	}
	if 50*dist(f, int(x[3])) < f || 50*dist(g, int(y[3])) < g {
		return false
	}
	for i := 1; i < 6; i++ {
		if x[i] == 0 || y[i] == 0 {
			if i%3 == 2 {
				continue
			}
			return false
		}
		p, q := int(x[i])*g, int(y[i])*f
		if dist(p, q) > max(6*max(f, g), min(p, q)/80) {
			return false
		}
	}
	return true
}

// When two clear strikes each leave two sustained tones, the quieter
// one can distinguish otherwise identical impacts. Only trust it with
// a single dominant tone and little masking.
func differentOvertone(a, b *Onset) bool {
	clear := func(o *Onset) bool {
		return o.Rise >= 30 && len(o.Attack) == 1 && len(o.Ringing) == 2 && len(o.Pulses) == 0 && len(o.Glide) == 0
	}
	return clear(a) && clear(b) && !alignedPeaks(a.Ringing, b.Ringing, 2)
}

// A tone heard clearly at both ends of a strike should at least be
// present at the start of the other one. With more resonances, different
// impacts can excite different subsets of the same object.
func differentRinging(a, b *Onset) bool {
	if min(a.Rise, b.Rise) < 20 || min(len(a.Ringing), len(b.Ringing)) == 0 || max(len(a.Ringing), len(b.Ringing)) > 2 {
		return false
	}
	overlap := func(x, y []uint16) bool {
		for _, p := range x {
			for _, q := range y {
				if dist(int(p), int(q)) <= max(10, int(min(p, q))/50) {
					return true
				}
			}
		}
		return false
	}
	return !overlap(a.Ringing, b.Ringing) && !overlap(a.Ringing, b.Attack) && !overlap(a.Attack, b.Ringing)
}

// One or two common pitches are weak evidence. They can support a
// series if all the attack tones persist, the pitches align and at
// least one drop was measured in both sounds to within 1 dB.
func sameTail(a, b Onset, score float64) bool {
	n := len(a.Fade)
	if n == 0 || n > 2 || n != len(b.Fade) || n != len(a.Attack) || n != len(b.Attack) ||
		!slices.Equal(a.Attack, a.Ringing) || !slices.Equal(b.Attack, b.Ringing) {
		return false
	}
	if n == 1 && score < .75 || n == 2 && !alignedPeaks(a.Attack, b.Attack, n) {
		return false
	}
	matched := false
	for i, hz := range a.Attack {
		f := b.Attack[i]
		if dist(int(hz), int(f)) > max(4, int(min(hz, f))/40) {
			return false
		}
		if x, y := a.Fade[i], b.Fade[i]; x != 0 && y != 0 {
			if dist(int(x), int(y)) > 2 {
				return false
			}
			matched = true
		}
	}
	return matched
}

// A room can give every impact the same loud resonances. Count one
// disagreement for a clear, steadily fading tone missing from the
// other sound, even allowing for a small pitch shift. More than one
// may be hidden by the same interfering sound.
func unmatchedTail(a, b Onset) bool {
	for i, hz := range a.Attack {
		if a.Fade[i] == 0 || !slices.Contains(a.Ringing, hz) {
			continue
		}
		near := func(p uint16) bool {
			return dist(int(hz), int(p)) <= max(12, int(min(hz, p))/25)
		}
		if !slices.ContainsFunc(b.Ringing, near) && !slices.ContainsFunc(b.Attack, near) {
			return true
		}
	}
	return false
}

func differentFade(a, b *Onset) bool {
	if len(a.Fade) == 0 || len(b.Fade) == 0 || len(a.Attack) != len(a.Fade) || len(b.Attack) != len(b.Fade) {
		return false
	}

	if max(len(a.Fade), len(b.Fade)) > 2 {
		// One disagreement can be an overlap. Look for two, counting
		// drops that differ by more than 6 dB in the same 80 ms.
		disagree := false
		for i, j := 0, 0; i < len(a.Fade) && j < len(b.Fade); {
			f, g := int(a.Attack[i]), int(b.Attack[j])
			if dist(f, g) <= max(9, min(f, g)/45) {
				x, y := int(a.Fade[i]), int(b.Fade[j])
				if min(x, y) > 0 && dist(x, y) > 12 {
					if disagree {
						return true
					}
					disagree = true
				}
				i++
				j++
			} else if f < g {
				i++
			} else {
				j++
			}
		}
		if min(len(a.Ringing), len(b.Ringing)) < 2 {
			return false
		}
		x, y := unmatchedTail(*a, *b), unmatchedTail(*b, *a)
		return x && y || disagree && (x || y)
	}
	if len(a.Fade) != len(b.Fade) {
		return false
	}
	for i, hz := range a.Attack {
		if dist(int(hz), int(b.Attack[i])) > max(25, int(min(hz, b.Attack[i]))*3/100) {
			return false
		}
	}
	// The decay of a single tone is easier to measure in isolation.
	limit := 4
	if len(a.Fade) == 1 {
		limit = 3
	}
	for i, x := range a.Fade {
		if y := b.Fade[i]; x != 0 && y != 0 && dist(int(x), int(y)) > limit {
			return true
		}
	}
	return false
}

// An overlapping sound can hide a reply at the instant of the attack.
// Only a proposed change needs this finer scan. Look for two new tones
// emerging together that also sounded together in three earlier examples.
func (q Probe) underneath(a *Audio, at int) bool {
	if a == nil || a.Rate < 8000 || a.length() < (at+q.tolerance+60)*a.Rate/1000 {
		return true
	}
	// Take the background from before the entire interval. A loud
	// attack can hide a steady tone and make it seem new in the tail.
	from := max(0, at-q.tolerance-140)
	part := a.cut(float64(from)/1000, float64(at+q.tolerance+140)/1000)
	first := (at - q.tolerance - from) / 20
	if first < 3 {
		return true
	}
	_, heard := part.lines()
	var tones []uint16
	for j := first + 1; j < len(heard) && from+j*20 <= at+q.tolerance+80; j++ {
		tones = tones[:0]
		for _, p := range heard[j] {
			if p.level < heard[j][0].level-40 {
				break
			}
			if before, ok := toneLevel(heard[first-3], p.hz); ok && before > p.level-8 {
				continue
			}
			tones = append(tones, uint16(math.Round(p.hz)))
		}
		if len(tones) < 2 {
			continue
		}
		slices.Sort(tones)
		support := 0
		for _, sample := range q.examples {
			if len(sample.Ringing) >= 2 && alignedPeaks(tones, sample.Ringing, 2) {
				support++
				if support >= 3 {
					return true
				}
			}
		}
	}
	return false
}
