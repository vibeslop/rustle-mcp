package acoustics

import (
	"cmp"
	"slices"
)

// In a long recording there are thousands of chances to match by
// accident. Compare the weakest agreement inside the group with the
// strongest alternative outside it. Use the same fixed reference for both.
const (
	pairMargin   = 1.0 / 3
	seriesMargin = .75
)

func spectralDistance(a, b *signature, score float64) float64 {
	x, y := a.onset.Foreground, b.onset.Foreground
	if size := a.foreground * b.foreground; size > 0 && len(x) == len(y) {
		return max(0, 1-(score+dot(x, y)/size)/2)
	}
	return 1 - score
}

// Return a lower score for a more distinctive group. A pair may also
// be confirmed by rises and falls that no other sound shares.
func (g Match) separation(ref *signature, all []signature, consistent bool) (float64, bool) {
	n := len(g.Hits)
	if g.Every > 0 && n >= 4 {
		return 0, false
	}
	a := &ref.onset
	nearest := 1.
	var within, rivalChange float64
	noise := len(a.Noise) > 0
	var farNoise int
	nearNoise := 4 * similarNoise
	var echo bool
	for i := range all {
		other := &all[i]
		b := &other.onset
		if dist(a.At, b.At) < 160 {
			continue
		}
		_, member := slices.BinarySearchFunc(g.Hits, b.At, byTime)
		if member && clearReflections(ref, other, .4) {
			echo = true
		}
		if noise {
			if d, ok := noiseDistance(a, b); ok {
				if member {
					farNoise = max(farNoise, d)
				} else {
					nearNoise = min(nearNoise, d)
				}
			} else if member {
				noise = false
			}
		}
		// A clearly different sequence of taps cannot compete for a series
		// of short impacts, even if they all ring at the same frequencies.
		if !member && n > 2 && !ref.broad && !other.broad && len(a.Pulses) > 0 && len(b.Pulses) > 0 && !samePulses(a.Pulses, b.Pulses) {
			continue
		}
		score := similarity(ref, other, 0)
		d := spectralDistance(ref, other, score)
		if member {
			within = max(within, d)
			continue
		}
		nearest = min(nearest, d)
		if score >= .75 {
			rivalChange = max(rivalChange, fluxScore(a.Flux, b.Flux))
		}
	}
	// For brief impacts, we already removed delays common to the room.
	// For broad noises use the changes in colour and decay when measured
	// across the whole group. Individual peaks can change on each strike.
	if echo {
		return 0, false
	}
	if noise {
		return float64(farNoise) / float64(max(1, nearNoise)), false
	}
	ratio := within / max(1e-8, nearest)
	var changes float64
	var sweeps int
	var taps, ringing bool
	for i := range g.Hits {
		b := &g.Hits[i]
		if len(b.Glide) > 0 {
			sweeps++
		}
		taps = taps || len(b.Pulses) > 0
		ringing = ringing || len(b.Ringing) > 0
		if b.At != a.At {
			changes += fluxScore(a.Flux, b.Flux)
		}
	}
	changes /= float64(n - 1)
	// A single sweep or a common tapping rhythm can move energy between
	// bands in much the same way. Require separate spectral evidence.
	plain := sweeps == 0 && !taps
	if n == 2 {
		distinct := plain || taps && ratio < .2
		if distinct && ratio <= 1 && changes >= .25 && changes >= rivalChange+.1 {
			return min(ratio, (1-changes)/2), true
		}
		return ratio, false
	}

	if sweeps < n && (consistent || changes >= .20 && changes >= rivalChange) {
		return min(ratio, (1-changes)/2), false
	}
	// A tight series with no clear pitch, or a repeated pitch contour,
	// can have little change left after subtracting the common envelope.
	tight := within <= 1-alikeEnough
	texture := plain && (!ringing || ref.alternatives >= manyAlternatives)
	contour := n >= 4 && sweeps == n
	if ratio <= pairMargin || tight && (texture || contour) {
		return ratio, false
	}
	return 1, false
}

// Standalone selects groups strong enough to cite on the sound alone.
// Weaker groups can still support a repeated sequence or be corroborated
// by independent motion. Those checks start with the largest groups.
func Standalone(groups []Match) []Match {
	if !slices.ContainsFunc(groups, func(g Match) bool { return g.ambiguity != 0 }) {
		return groups
	}
	candidates := slices.DeleteFunc(slices.Clone(groups), func(g Match) bool { return g.ambiguity > seriesMargin })
	slices.SortStableFunc(candidates, func(a, b Match) int { return cmp.Compare(a.ambiguity, b.ambiguity) })
	return candidates
}

// Measure the mean agreement of each hit with all the others.
// A returning sound can have a close spectral neighbour whose
// frequencies rise and fall quite differently. Only trim a lone
// outlier when the others corroborate one another. Keep the fixed
// reference and leave regular sequences alone.
func (g *Match) checkSeries(ref *signature) bool {
	n := len(g.Hits)
	if n < 3 || g.Every > 0 || ref.alternatives >= 2*manyAlternatives {
		return false
	}
	for _, h := range g.Hits {
		// A truncated view tells us nothing about the changes.
		if len(h.Flux) != fluxFrames {
			return false
		}
	}
	support := make([]float64, n)
	for i, a := range g.Hits {
		for j, b := range g.Hits[:i] {
			m := fluxScore(a.Flux, b.Flux) / float64(n-1)
			support[i] += m
			support[j] += m
		}
	}
	const agreement = .15
	weakest := slices.Min(support)
	if weakest >= agreement {
		return true
	}
	if n < 4 {
		return false
	}
	k := slices.Index(support, weakest)
	next := slices.Min(slices.Delete(support, k, k+1))
	if next < agreement || weakest >= next/2 || g.Hits[k].At == ref.onset.At {
		return false
	}
	g.Hits = slices.Delete(g.Hits, k, k+1)
	g.Similarity = 1
	for i := range g.Hits {
		other := signatureOf(g.Hits[i])
		g.Similarity = min(g.Similarity, similarity(ref, &other, 0))
	}
	return true
}
