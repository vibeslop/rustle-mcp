package acoustics

import (
	"cmp"
	"math"
	"slices"
)

// Match is a set of similar attacks, not an assertion about a physical source.
// The first timestamp, unlike an assigned letter, is useful on its own.
type Match struct {
	Hits       []Onset
	Every      int     // ms, only for a steady rhythm
	Similarity float64 // least agreement with the reference sound
	ambiguity  float64
}

const (
	manyAlternatives = 16
	blocks           = 12
	alikeEnough      = 0.925
	// With less agreement, corroborate the print against the energy
	// above the room noise when both measurements are available.
	strongMatch = .96
	sameEnergy  = .90
	// A noisy tail can obscure the match. The start can resolve a
	// borderline comparison, never two unrelated spectra.
	recheckAt = 0.65
	// A single match is much easier to find by chance than a series.
	pairOnly = 0.995
)

type signature struct {
	onset                       Onset
	print                       bounds
	smoothed                    []byte
	foreground                  float64
	early                       reflective
	support, drop, alternatives int
	lead                        *signature
	narrow, broad               bool
	matched                     bool
	firstRhythm                 []int
	rhythms                     int
	varied                      bool
}

// The length of each block gives a cheap upper bound on its dot product
// with any other block. Store the lengths once before comparing.
type bounds struct {
	size  float64
	parts [blocks]float64
}

func lengths(values []byte) bounds {
	var b bounds
	for i, v := range values {
		b.parts[i*blocks/len(values)] += float64(v) * float64(v)
	}
	for i, square := range b.parts {
		b.size += square
		b.parts[i] = math.Sqrt(square)
	}
	b.size = math.Sqrt(b.size)
	return b
}

func (a *bounds) upper(b *bounds) float64 {
	var bound float64
	for i := range blocks {
		bound += a.parts[i] * b.parts[i]
	}
	return bound + 1e-8 // a value exactly on the threshold must survive rounding
}

func signatureOf(o Onset) signature {
	s := signature{onset: o, print: lengths(o.Print), foreground: math.Sqrt(dot(o.Foreground, o.Foreground))}
	s.broad = spread(o.Print, 2)
	// This drop belongs to the event. In dense percussion the same
	// print can participate in thousands of comparisons.
	if n := len(o.Print) / slicesPerPrint; n > 0 && o.Rise >= 24 && len(o.Attack) != 0 {
		s.drop = int(slices.Max(o.Print[:n])) - int(slices.Max(o.Print[2*n:]))
	}
	// A brief rise confined to a narrow part of the spectrum can be
	// little more than the response of the room to a click.
	if n := len(o.Print) / slicesPerPrint; n > 0 && len(o.Ringing) == 0 && len(o.Attack) < 2 && len(o.Glide) == 0 && o.Activity != 0 {
		s.narrow = !diffuse(o.Print[:n])
	}
	return s
}

func opposite(a, b int8) bool { return a > 45 && b < -45 || a < -45 && b > 45 }

// A measured absence of narrow peaks permits a broadband comparison.
// The start of a span may have too little context to measure them at all.
func canRecheck(a, b []uint16) bool {
	return a != nil && b != nil && len(a) == len(b) && (len(a) == 0 || len(a) >= 3)
}

// A tone or two can easily coincide. With several distinct resonances,
// require the whole set to agree, including the quieter ones.
func sameAttack(a, b Onset) bool {
	if !canRecheck(a.Attack, b.Attack) {
		return false
	}
	if len(a.Attack) != 0 {
		for i, hz := range a.Attack {
			other := b.Attack[i]
			if dist(int(hz), int(other)) > max(15, int(min(hz, other))/40) {
				return false
			}
		}
		return sameResonances(a.Attack, b.Attack)
	}
	// For a sound without clear tones, emphasise its strongest changes
	// in the first 100 ms. Squaring suppresses faint background detail.
	if len(a.Print) != len(b.Print) {
		return false
	}
	var dot, x, y float64
	for i, v := range a.Print[:2*len(a.Print)/slicesPerPrint] {
		p, q := float64(v)*float64(v), float64(b.Print[i])*float64(b.Print[i])
		dot += p * q
		x += p * p
		y += q * q
	}
	return dot > 0 && dot*dot >= 0.94*0.94*x*y
}

// Compare the drop from the attack to the last slice only when both
// sounds stand well above the background. With many sustained tones,
// a change in striking force can make a different one dominate the tail.
func differentDecay(x, y *signature) bool {
	if dist(x.drop, y.drop) <= 6*printUnitsPerDB {
		return false
	}
	a, b := &x.onset, &y.onset
	rise := min(a.Rise, b.Rise)
	if rise < 24 || min(len(a.Attack), len(b.Attack)) == 0 {
		return false
	}
	return max(len(a.Attack), len(b.Attack)) <= 2 || rise >= 30 && min(len(a.Ringing), len(b.Ringing)) < 3
}

// Test finer detail only after two sounds have matched. Missing or
// masked detail cannot confirm or rule out a match by itself.
func differentPeaks(a, b []uint16) bool {
	if len(a) != 6 || len(b) != 6 {
		return false
	}
	missing := func(hz uint16, in []uint16) bool {
		for _, p := range in {
			if p != 0 && dist(int(p), int(hz)) <= max(40, int(hz)/40) {
				return false
			}
		}
		return true
	}
	// A single extra tone might come from an overlapping sound.
	// Require a disagreement in both the attack and its decay.
	differ := func(x, y []uint16) bool {
		for i, hz := range x {
			if hz == 0 || y[i] == 0 {
				break
			}
			if missing(hz, y) || missing(y[i], x) {
				return true
			}
		}
		return false
	}
	return differ(a[:3], b[:3]) && differ(a[3:], b[3:])
}

// The usual print has three frames of 64 bands. Other sizes and
// machines without a vector kernel use the same integer sum below.
var fullDot func(a, b *[192]byte) int

func dot(a, b []byte) float64 {
	if fullDot != nil && len(a) == 192 && len(b) == 192 {
		return float64(fullDot((*[192]byte)(a), (*[192]byte)(b)))
	}
	var total int64
	for len(a) >= 4 {
		_ = b[3]
		total += int64(a[0])*int64(b[0]) + int64(a[1])*int64(b[1]) + int64(a[2])*int64(b[2]) + int64(a[3])*int64(b[3])
		a, b = a[4:], b[4:]
	}
	for i, x := range a {
		total += int64(x) * int64(b[i])
	}
	return float64(total)
}

// Any score above the cutoff is identical to an exhaustive comparison.
func similarity(a, b *signature, cutoff float64) float64 {
	x, y := &a.onset, &b.onset
	size := a.print.size * b.print.size
	if len(x.Print) != len(y.Print) || size == 0 || opposite(x.Pan, y.Pan) || cutoff > 0 && a.print.upper(&b.print) < size*cutoff {
		return 0
	}
	return min(1, dot(x.Print, y.Print)/size)
}

// Keep a total order even when two views of the same instant resolve
// different details. The first is the observation to keep.
func compareOnsets(a, b Onset) int {
	if a.At != b.At {
		return cmp.Compare(a.At, b.At)
	}
	detail := func(peaks []uint16) int {
		if peaks == nil {
			return -1
		}
		return len(peaks)
	}
	return cmp.Or(cmp.Compare(b.Rise, a.Rise),
		cmp.Compare(b.Peak, a.Peak), cmp.Compare(len(b.Peaks), len(a.Peaks)),
		cmp.Compare(detail(b.Attack), detail(a.Attack)),
		cmp.Compare(len(b.Ringing), len(a.Ringing)), cmp.Compare(len(b.Fade), len(a.Fade)),
		cmp.Compare(len(b.Foreground), len(a.Foreground)), cmp.Compare(len(b.Bursts), len(a.Bursts)),
		cmp.Compare(len(b.Flux), len(a.Flux)),
		cmp.Compare(len(b.Glide), len(a.Glide)), cmp.Compare(len(b.Noise), len(a.Noise)),
		cmp.Compare(len(b.Contour), len(a.Contour)), slices.Compare(a.Contour, b.Contour),
		cmp.Compare(len(b.Reflections), len(a.Reflections)), slices.Compare(a.Reflections, b.Reflections),
		cmp.Compare(len(b.Pulses), len(a.Pulses)), cmp.Compare(b.Activity, a.Activity),
		slices.Compare(a.Print, b.Print), slices.Compare(a.Peaks, b.Peaks), slices.Compare(a.Attack, b.Attack),
		slices.Compare(a.Fade, b.Fade), slices.Compare(a.Ringing, b.Ringing),
		slices.Compare(a.Foreground, b.Foreground), slices.Compare(a.Bursts, b.Bursts), slices.Compare(a.Flux, b.Flux),
		slices.Compare(a.Glide, b.Glide),
		slices.Compare(a.Noise, b.Noise), slices.Compare(a.Pulses, b.Pulses), cmp.Compare(a.Offset, b.Offset), cmp.Compare(b.GlideDrop, a.GlideDrop),
		cmp.Compare(a.Hz, b.Hz), cmp.Compare(a.Pan, b.Pan))
}

// AlreadyIn checks every measurement. Another view at the same time
// can resolve previously hidden resonances.
func (e Evidence) AlreadyIn(history []Onset) bool {
	for _, o := range e.Events {
		i, ok := slices.BinarySearchFunc(history, o.At, byTime)
		if !ok || compareOnsets(o, history[i]) != 0 {
			return false
		}
		history = history[i+1:]
	}
	return true
}

// Merge orders observations by time and removes duplicate views of a sound.
func (current Evidence) Merge(remembered []Onset) []Onset {
	events := slices.Concat(remembered, current.Events)
	slices.SortFunc(events, compareOnsets)
	// Two independently decoded views of an attack can differ by a few ms.
	// Keep just the clearer measurement for it, never count it as a recurrence.
	unique := events[:0]
	for _, o := range events {
		if len(o.Print) == 0 {
			continue
		}
		if i := len(unique) - 1; i >= 0 && o.At-unique[i].At < 40 {
			if o.Rise > unique[i].Rise {
				unique[i] = o
			}
			continue
		}
		unique = append(unique, o)
	}
	clear(events[len(unique):])
	return unique
}

// When the room or the microphone changes, the strongest peaks need
// not agree. Look for corresponding rises and falls in many bands.
// One moving pitch or a common sequence of taps can give a false match.
func agrees(a, b *signature, score float64, checkRivals bool) bool {
	// The first and last taps of a rattle can have the same spectrum.
	// Use their timing only when the leading strikes also sound alike.
	if a.lead != nil || b.lead != nil {
		x, y := cmp.Or(a.lead, a), cmp.Or(b.lead, b)
		da, db := a.onset.At-x.onset.At, b.onset.At-y.onset.At
		if dist(da, db) > max(6, max(da, db)/8) && similarity(x, y, alikeEnough) >= alikeEnough {
			return false
		}
	}
	if compatible(a, b, score) && (!checkRivals || distinctive(a, b, score)) {
		return true
	}
	x, y := &a.onset, &b.onset
	size := a.foreground * b.foreground
	return score >= .85 && withoutSweepOrTaps(x, y) && size > 0 && len(x.Foreground) == len(y.Foreground) &&
		dot(x.Foreground, y.Foreground) >= .8*size && fluxScore(x.Flux, y.Flux) >= .30
}

func withoutSweepOrTaps(a, b *Onset) bool {
	return len(a.Glide)+len(b.Glide)+len(a.Pulses)+len(b.Pulses) == 0
}

// Two attacks must agree in the original spectrum even when a second
// measurement confirms them. Never increase a reported similarity.
func compatible(a, b *signature, score float64) bool {
	x, y := &a.onset, &b.onset
	tones := min(len(x.Ringing), len(y.Ringing))
	size := a.foreground * b.foreground
	measured := size > 0 && len(x.Foreground) == len(y.Foreground)
	masked := measured && tones < 2 && min(x.Rise, y.Rise) < 20
	motion := min(len(x.Attack), len(y.Attack)) < 2 && len(x.Bursts) > 0 && len(y.Bursts) > 0
	contacts := len(x.Pulses) > 0 && len(y.Pulses) > 0
	tails := len(x.Fade) > 0 && len(x.Fade) <= 2 && len(x.Fade) == len(y.Fade)
	sweep := tones < 3 && len(x.Glide) > 0 && len(y.Glide) > 0
	brief := briefImpacts(a, b)
	if score < alikeEnough && !brief && !contacts && !tails && tones < 3 && !motion &&
		!canRecheck(x.Attack, y.Attack) && !(measured && tones < 2 && score >= .72) && !(sweep && score >= .80) {
		return false
	}
	if differentFade(x, y) || differentPulses(x, y) || differentOvertone(x, y) {
		return false
	}
	if brief {
		raw, detail := reflectionScore(a, b)
		if raw >= .35 && detail >= a.early.limit && measured && dot(x.Foreground, y.Foreground) >= .40*size {
			return true
		}
		if a.early.limit >= .45 && (raw < .4 || detail < .3) || score < strongMatch && (raw < .3 || detail < .1) {
			return false
		}
	}
	// With no further contact after the first 30 ms, this narrow
	// envelope alone needs very close agreement.
	if a.narrow && b.narrow && min(x.Activity, y.Activity)>>10 == 0 && score < .97 && !timedTogether(*x, *y, .40) {
		return false
	}
	if contacts && score >= .8 && samePulseSound(*x, *y) {
		return true
	}
	// A scrape can excite different peaks as the sound or microphone
	// moves. If the energy is spread across many bands, require the
	// same slopes between them instead of identical individual tones.
	if measured && score >= alikeEnough && withoutSweepOrTaps(x, y) &&
		dot(x.Foreground, y.Foreground) >= .75*size && spread(x.Foreground, 8) && spread(y.Foreground, 8) &&
		sameSlopes(x.Print, y.Print, .90) && !differentNoise(x, y, false) {
		return true
	}
	if score >= .8 && sameContour(x, y) {
		return true
	}
	if differentDecay(a, b) {
		return false
	}
	if tones >= 3 && sameResonances(x.Ringing, y.Ringing) {
		return true
	}
	if score >= .75 && movingPeaks(x, y) {
		if ok, _ := glides(*x, *y, false); ok {
			return true
		}
	}
	if differentRinging(x, y) || differentPeaks(x.Peaks, y.Peaks) || differentNoise(x, y, false) {
		return false
	}
	var sameGlide bool
	if sweep {
		agree, conflict := glides(*x, *y, false)
		if conflict {
			return false
		}
		sameGlide = agree && max(len(x.Attack), len(y.Attack)) < 2
	}
	if score >= strongMatch || tails && sameTail(*x, *y, score) {
		return true
	}
	if score >= .90 {
		if d, ok := contourDistance(x, y); ok && d <= 5*contourUnit/2 {
			return true
		}
	}
	energy := 0.0
	if measured {
		energy = dot(x.Foreground, y.Foreground)
	}
	if sameGlide && score >= .80 && (!measured || energy >= .80*size) {
		return true
	}
	if (!measured || energy >= sameEnergy*size) &&
		(score >= alikeEnough || sameAttack(*x, *y) || measured && tones < 2 && score >= .72) {
		return true
	}
	// If background noise covers part of a series, use the clearer
	// agreement over time to corroborate a weaker spectral match.
	if masked && score >= .85 && sameTexture(*x, *y, .80, .70) {
		return true
	}
	// Occasional peaks can line up in unrelated broadband sounds.
	// Reject them if their dominant bands are almost disjoint.
	if motion && (!measured || energy >= .35*size) && timedTogether(*x, *y, .26) {
		return true
	}
	// A wavering sound can move its energy into neighbouring bands.
	// Use a close match there only to support an already similar pair.
	return measured && tones < 2 && score >= .8 && energy >= .7*size &&
		len(x.Pulses)+len(y.Pulses) == 0 && similarBands(a, b)
}

// With many similar alternatives in the same recording, require a
// second precise cue or strong agreement in both spectral measurements.
// The number of alternatives is measured before groups are assigned.
func distinctive(a, b *signature, score float64) bool {
	if score >= pairOnly || max(a.alternatives, b.alternatives) < manyAlternatives {
		return true
	}
	p, q := &a.onset, &b.onset
	// If many other noises have this envelope, a few evenly spaced
	// pulses by themselves say very little about which ones recur.
	if score < .98 && (a.broad || b.broad) && len(p.Pulses)+len(q.Pulses) > 0 {
		return false
	}
	if clearReflections(a, b, .4) || timedTogether(*p, *q, .5) || samePulses(p.Pulses, q.Pulses) && samePulseSound(*p, *q) {
		return true
	}
	if score >= .90 && min(len(p.Ringing), len(q.Ringing)) >= 4 && sameResonances(p.Ringing, q.Ringing) {
		return true
	}
	if d, ok := noiseDistance(p, q); ok && d <= similarNoise {
		return true
	}
	energy := score
	if size := a.foreground * b.foreground; size > 0 && len(p.Foreground) == len(q.Foreground) {
		energy = dot(p.Foreground, q.Foreground) / size
	}
	if d, ok := contourDistance(p, q); ok {
		return d <= 3*contourUnit/2 && score+energy >= 2*sameEnergy
	}
	return score+energy >= 2*strongMatch || score+energy >= 2*alikeEnough && len(p.Glide)+len(q.Glide) == 0 &&
		max(len(p.Ringing), len(q.Ringing)) < 2 && sameSlopes(p.Print, q.Print, .94)
}

// The same resonator may be struck in several different rhythms.
// Once that happens a burst without clear timing is ambiguous.
func (a *signature) ambiguousRhythm() bool { return a.varied && a.rhythms >= 4 }

func (a *signature) hearRhythm(times []int) {
	if len(a.onset.Pulses) != 0 || len(times) == 0 || a.ambiguousRhythm() {
		return
	}
	a.rhythms++
	if a.firstRhythm == nil {
		a.firstRhythm = times
	} else if !a.varied && !samePulses(a.firstRhythm, times) {
		a.varied = true
	}
}

// A weak first occurrence is a poor reference. Prefer an example with
// several independently confirmed matches. Only those with any possible
// partner enter grouping. No pairwise table is kept for a long recording.
func references(events []Onset) ([]signature, []*signature) {
	values := make([]signature, len(events))
	for i, o := range events {
		values[i] = signatureOf(o)
		// A second impact during the decay may be detected as a weaker
		// attack. Look back only over the duration of a print.
		if o.Rise < 20 {
			for j := i - 1; j >= 0 && o.At-events[j].At < 200; j-- {
				if events[j].Rise >= 24 && similarity(&values[i], &values[j], recheckAt) >= recheckAt {
					values[i].lead = &values[j]
					break
				}
			}
		}
	}
	prepareRoom(values)
	for i, o := range events {
		a := &values[i]
		for j := range i {
			b := &values[j]
			if o.At-b.onset.At < 160 {
				continue
			}
			score := similarity(a, b, recheckAt)
			if score >= .85 {
				a.hearRhythm(b.onset.Pulses)
				b.hearRhythm(o.Pulses)
			}
			if score >= .75 {
				a.alternatives++
				b.alternatives++
			}
			if score < recheckAt || !agrees(a, b, score, false) {
				continue
			}
			a.matched, b.matched = true, true
			if d, ok := noiseDistance(&o, &b.onset); ok {
				if d > closeNoise {
					continue
				}
			} else if score < strongMatch && !clearReflections(a, b, .30) && !sameResonances(o.Ringing, b.onset.Ringing) && !movingPeaks(&o, &b.onset) && !timedTogether(o, b.onset, .26) {
				continue
			}
			a.support++
			b.support++
		}
	}
	var order []*signature
	for i := range values {
		v := &values[i]
		if v.matched && !v.ambiguousRhythm() {
			order = append(order, v)
		}
	}
	slices.SortStableFunc(order, func(a, b *signature) int { return cmp.Compare(b.support, a.support) })
	return values, order
}

// Two examples alone need more evidence than a series. A repeat can
// stand out above noise even if neither strike was particularly loud.
func convincingPair(a, b Onset, score float64, crowded bool) bool {
	if b.At-a.At < 300 {
		return false
	}
	// A few cycles of broadband noise often line up by chance.
	if score < strongMatch && len(a.Pulses)+len(b.Pulses) > 0 && spread(a.Print, 2) && spread(b.Print, 2) {
		return false
	}
	if !crowded && withoutSweepOrTaps(&a, &b) && score >= .8 && fluxScore(a.Flux, b.Flux) >= .30 {
		return true
	}
	if score >= .9 && !crowded && sameContour(&a, &b) {
		return true
	}
	if score >= .8 && (!crowded || score >= .9) && samePulses(a.Pulses, b.Pulses) && samePulseSound(a, b) {
		return true
	}
	if score >= .85 && min(len(a.Ringing), len(b.Ringing)) >= 4 && sameResonances(a.Ringing, b.Ringing) {
		return true
	}
	if crowded {
		// With hundreds of chances to match, require a precise sweep,
		// simultaneous bursts, a close noise profile or a near-exact copy.
		if len(a.Glide) > 0 && len(b.Glide) > 0 {
			return score >= .95 && matchingGlide(a, b, true)
		}
		return score >= pairOnly && min(a.Rise, b.Rise) >= 18 ||
			score >= .90 && timedTogether(a, b, .5) ||
			len(a.Noise) > 0 && len(b.Noise) > 0 && score >= .9
	}
	// A broad, fading envelope can match many unrelated sounds.
	if d, ok := contourDistance(&a, &b); ok && score < pairOnly && !timedTogether(a, b, .26) {
		return score >= .90 && d <= 5*contourUnit/4
	}
	return score >= pairOnly && min(a.Rise, b.Rise) >= 18 ||
		score >= alikeEnough && sameTexture(a, b, sameEnergy, .65) ||
		score >= .80 && (timedTogether(a, b, .40) || matchingGlide(a, b, false))
}

// The room and microphone can colour unrelated sounds alike. For two
// broadband sounds, require both similar energy and a similar change
// over time after removing the steady part of each frequency band.
func sameTexture(a, b Onset, amplitude, change float64) bool {
	if min(len(a.Ringing), len(b.Ringing)) >= 2 || len(a.Glide) > 0 || len(b.Glide) > 0 {
		return false
	}
	x, y := a.Foreground, b.Foreground
	if len(x) == 0 || len(x) != len(y) || len(x)%3 != 0 {
		return false
	}
	xx, yy, xy := dot(x, x), dot(y, y), dot(x, y)
	if xy == 0 || xy < amplitude*math.Sqrt(xx*yy) {
		return false
	}
	// Three times the centred dot products, without a second copy.
	dx, dy, dxy := 3*xx, 3*yy, 3*xy
	n := len(x) / 3
	for i := range n {
		p := float64(x[i]) + float64(x[i+n]) + float64(x[i+2*n])
		q := float64(y[i]) + float64(y[i+n]) + float64(y[i+2*n])
		dx -= p * p
		dy -= q * q
		dxy -= p * q
	}
	return dx >= .05*xx && dy >= .05*yy && dxy >= change*math.Sqrt(dx*dy)
}

func matchingGlide(a, b Onset, strict bool) bool {
	if max(len(a.Attack), len(b.Attack)) >= 2 || min(len(a.Ringing), len(b.Ringing)) >= 3 {
		return false
	}
	agree, _ := glides(a, b, strict)
	return agree
}

func timedTogether(a, b Onset, threshold float64) bool {
	if min(len(a.Attack), len(b.Attack)) >= 2 || !sameBursts(a.Bursts, b.Bursts, threshold) {
		return false
	}
	// A sweep can light up one band after another. In clear audio
	// require a genuinely broad sound before trusting this cue.
	return min(a.Rise, b.Rise) < 24 || diffuse(a.Print) && diffuse(b.Print)
}

// Matches compares only acoustic measurements. The reference stays fixed so
// a slow chain of near-matches cannot turn one sound into a different one.
func Matches(unique []Onset) []Match {
	const many = 24
	type group struct {
		ref *signature
		Match
		early bool
		side  int8 // a centred first strike mustn't join opposite sides
	}
	var groups []group
	all, refs := references(unique)
	for _, q := range refs {
		o := q.onset
		which, best := -1, recheckAt
		for i := range groups {
			g := &groups[i]
			if opposite(g.side, o.Pan) {
				continue
			}
			score := similarity(q, g.ref, best)
			crowded := max(q.alternatives, g.ref.alternatives) >= manyAlternatives
			if score < best || !agrees(q, g.ref, score, len(unique) > many) || slices.ContainsFunc(g.Hits, func(h Onset) bool {
				return dist(o.At, h.At) < 160 || differentFade(&o, &h) || differentNoise(&o, &h, crowded) ||
					differentGlideDrop(&o, &h) || differentPulses(&o, &h) || differentOvertone(&o, &h)
			}) {
				continue
			}
			which, best = i, score
		}
		if which < 0 {
			groups = append(groups, group{q, Match{Hits: []Onset{o}, Similarity: 1}, false, o.Pan})
			continue
		}
		g := &groups[which]
		if o.Pan > 45 || o.Pan < -45 {
			g.side = o.Pan
		}
		if len(g.Hits) == 1 && best >= .70 && len(unique) <= many {
			g.early = clearReflections(q, g.ref, .4)
		}
		g.Hits = append(g.Hits, o)
		g.Similarity = min(g.Similarity, best)
	}
	// Use the full set of observations. Dividing a recording into
	// shorter requests must not give weak pairs a lower bar.
	var profiles int
	for i := range unique {
		if len(unique[i].Noise) > 0 {
			profiles++
		}
	}
	var out []Match
	for i := range groups {
		g := &groups[i].Match
		if len(g.Hits) < 2 || weakNoiseGroup(g.Hits, profiles > many) {
			continue
		}
		slices.SortFunc(g.Hits, func(a, b Onset) int { return cmp.Compare(a.At, b.At) })
		if len(g.Hits) >= 3 {
			gap := (g.Hits[len(g.Hits)-1].At - g.Hits[0].At) / (len(g.Hits) - 1)
			steady := true
			for j := 1; j < len(g.Hits); j++ {
				if dist(g.Hits[j].At-g.Hits[j-1].At, gap) > max(15, gap/12) {
					steady = false
					break
				}
			}
			if steady {
				g.Every = gap
			}
		}
		// Beyond 64 starts there are over two thousand possible pairs.
		var corroborated bool
		if len(unique) > 64 {
			consistent := g.checkSeries(groups[i].ref)
			g.ambiguity, corroborated = g.separation(groups[i].ref, all, consistent)
		}
		if len(g.Hits) == 2 {
			x, y := g.Hits[0], g.Hits[1]
			if corroborated || groups[i].early {
				if y.At-x.At < 300 {
					continue
				}
			} else if g.ambiguity > pairMargin || !convincingPair(x, y, g.Similarity, len(unique) > many) {
				continue
			}
		}
		out = append(out, *g)
	}
	slices.SortStableFunc(out, func(a, b Match) int {
		return cmp.Or(cmp.Compare(len(b.Hits), len(a.Hits)), cmp.Compare(b.Similarity, a.Similarity))
	})
	return out
}

func dist(a, b int) int { return max(a-b, b-a) }
