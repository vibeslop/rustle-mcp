package acoustics

import (
	"math"
	"slices"
)

// strokeDeep is how far below a stroke's loudest pitch, in dB, another still counts as raised
// by it. From 15 to 20 all but one or none of 30 recordings of one bell or several are told
// apart; at 12 and at 28 more fail.
const strokeDeep = 17

// Several is whether things of different pitch are struck in turn in [start, end), as church
// bells are. A bell has many pitches of its own, which swell and fade by themselves, but a
// stroke raises them all at once. So strokes that raise other pitches are another bell's.
func (a *Audio) Several(start, end float64) bool {
	_, heard := a.cut(start, min(end, start+60)).lines()
	near := func(n int, hz float64) float64 {
		best := math.Inf(-1)
		if n >= 0 && n < len(heard) {
			for _, p := range heard[n] {
				if math.Abs(p.hz/hz-1) < 0.012 {
					best = max(best, p.level)
				}
			}
		}
		return best
	}
	// raised are the pitches at least 6 dB louder just after hop n than at any time just before.
	raised := func(n int) []peak {
		var out []peak
		for _, p := range heard[n] {
			before := toneFaint - 6.0
			for k := n - 9; k <= n-4; k++ {
				before = max(before, near(k, p.hz))
			}
			if p.level > before+6 && near(n+2, p.hz) > before+6 && near(n+4, p.hz) > before+4 {
				out = append(out, p)
			}
		}
		// A stroke's faint pitches are often another one's, dying away.
		loudest := float64(toneFaint)
		for _, p := range out {
			loudest = max(loudest, p.level)
		}
		return slices.DeleteFunc(out, func(p peak) bool { return p.level < loudest-strokeDeep })
	}
	type bell struct {
		pitches []peak
		strokes int
	}
	var bells []*bell
	strokes, missed := 0, 0
	for n := 9; n+4 < len(heard); n++ {
		now := raised(n)
		if len(now) < 3 {
			continue
		}
		// The stroke is where most pitches have risen.
		best := n
		for k := n + 1; k <= n+4 && k+4 < len(heard); k++ {
			if more := raised(k); len(more) > len(now) {
				best, now = k, more
			}
		}
		n = best + 6
		strokes++
		alike, which := 0.0, -1
		for i, b := range bells {
			shared := 0
			for _, p := range now {
				if slices.ContainsFunc(b.pitches, func(q peak) bool { return math.Abs(p.hz/q.hz-1) < 0.015 }) {
					shared++
				}
			}
			if s := float64(shared) / float64(min(len(now), len(b.pitches))); s > alike {
				alike, which = s, i
			}
		}
		switch {
		case alike >= 0.4:
			bells[which].strokes++
		case alike < 0.2:
			bells = append(bells, &bell{now, 1})
			missed++
		}
	}
	count := 0
	for _, b := range bells {
		if b.strokes >= 3 {
			count++
		}
	}
	return count >= 2 && strokes >= 2*missed
}
