package acoustics

import (
	"cmp"
	"slices"
)

// Pattern is a repeated order, or a gap in an otherwise regular series.
// First and Then point at actual sounds. Expected, when set, is an estimate,
// never a sound or a search hit. Other is an observed different attack.
type Pattern struct {
	First, Then, Delay, Count int
	At, Expected, Other       int
}

// A precise start is more useful than many weak coincidences. Restrict a
// second look to a predicted time, after at least three examples.
type Recheck func(Probe) bool

// Probe puts a question about an apparent gap or change on the recording
// clock. The audio provider may already hold a longer span containing it.
type Probe struct {
	At        int
	tolerance int
	examples  []Onset
	quiet     bool
	disjoint  bool
}

func (e Evidence) Patterns(groups []Match, check Recheck) []Pattern {
	var out []Pattern
	// Dense music can have hundreds of recurring notes. Only investigate
	// the most frequent series and never pair every note with every other.
	groups = groups[:min(len(groups), 12)]
	used := make([]bool, len(groups))
	for i, a := range groups {
		if len(a.Hits) < 3 {
			continue
		}
		if p, ok := e.skipped(a, check); ok {
			out = append(out, p)
			used[i] = true
		}
	}
	type pair struct {
		a, b int
		Pattern
	}
	var order []pair
	for i, a := range groups {
		if len(a.Hits) < 3 || used[i] {
			continue
		}
		for j, b := range groups {
			if i == j || len(b.Hits) < 3 || used[j] {
				continue
			}
			if p, ok := e.sequence(a, b); ok {
				order = append(order, pair{i, j, p})
			}
		}
	}
	// Two alternating sounds imply both A-B and B-A. Keep the more
	// consistent order, breaking ties in favour of the shorter wait.
	slices.SortStableFunc(order, func(a, b pair) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Delay, b.Delay))
	})
	for _, pair := range order {
		if used[pair.a] || used[pair.b] {
			continue
		}
		used[pair.a], used[pair.b] = true, true
		p := pair.Pattern
		if p.Expected != 0 {
			b := groups[pair.b]
			if !e.inspect(&p, b.Hits, tolerance(p.Delay), check) {
				// A masked or clipped interval is not a gap. Only mention
				// the observed pairs if at least one falls in this span.
				if p.At < e.Start || p.At >= e.End {
					continue
				}
				p.Expected = 0
			} else {
				p.At = p.Expected
			}
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b Pattern) int {
		if (a.Expected > 0) != (b.Expected > 0) {
			return cmp.Compare(b.Expected, a.Expected)
		}
		return cmp.Compare(b.Count, a.Count)
	})
	return out[:min(len(out), 2)]
}

func tolerance(delay int) int { return max(45, min(130, delay/7)) }

func (e Evidence) sequence(a, b Match) (Pattern, bool) {
	var delays []int
	for i, h := range a.Hits {
		k, _ := slices.BinarySearchFunc(b.Hits, h.At+120, byTime)
		if k == len(b.Hits) {
			continue
		}
		d := b.Hits[k].At - h.At
		if d <= 2500 && (i+1 == len(a.Hits) || b.Hits[k].At < a.Hits[i+1].At) {
			delays = append(delays, d)
		}
	}
	if len(delays) < 3 {
		return Pattern{}, false
	}
	slices.Sort(delays)
	delay := delays[len(delays)/2]
	tol := tolerance(delay)
	// When many candidates would fit the tolerance by chance, order alone
	// is uninformative.
	if b.Hits[len(b.Hits)-1].At-b.Hits[0].At < (len(b.Hits)-1)*6*tol {
		return Pattern{}, false
	}
	p := Pattern{At: -1, Delay: delay}
	last := -1
	for _, h := range a.Hits {
		at := h.At + delay
		k, _ := slices.BinarySearchFunc(b.Hits, max(h.At+120, at-tol), byTime)
		if k > last && k < len(b.Hits) && b.Hits[k].At <= at+tol {
			if p.Count == 0 {
				p.First, p.Then = h.At, b.Hits[k].At
			}
			last = k
			p.Count++
			if p.At < 0 {
				// Don't take a slice between two remembered sounds
				// as evidence that either occurred in this request.
				if h.At >= e.Start && h.At < e.End {
					p.At = h.At
				} else if t := b.Hits[k].At; t >= e.Start && t < e.End {
					p.At = t
				}
			}
		} else if p.Count >= 3 && at-tol >= e.Start && at+tol+100 <= e.End {
			p.Expected = at
		}
	}
	return p, p.Count >= 3 && p.Count*4 >= len(a.Hits)*3 && p.Count*4 >= len(b.Hits)*3 && (p.At >= 0 || p.Expected > 0)
}

func byTime(a Onset, t int) int { return cmp.Compare(a.At, t) }

// A double interval counts only inside a series with at least three ordinary
// intervals. With one missing beat, n observations span exactly n periods.
func (e Evidence) skipped(a Match, check Recheck) (Pattern, bool) {
	n := len(a.Hits)
	if n < 5 || a.Every != 0 {
		return Pattern{}, false
	}
	first := a.Hits[0].At
	span := a.Hits[n-1].At - first
	tick := func(i int) int { return int((int64(span)*int64(i) + int64(n/2)) / int64(n)) }
	period := tick(1)
	if period < 300 || period > 10000 {
		return Pattern{}, false
	}
	tol := tolerance(period)
	p := Pattern{First: first, Then: first, Delay: period, Count: n - 2}
	// Allow half an interval's timing error at each end. Check every
	// onset against the same clock, so small errors cannot accumulate.
	beat := 1
	for i := 1; i < n; i++ {
		t := a.Hits[i].At - first
		if dist(t, tick(beat)) > tol/2 {
			if p.Expected != 0 || dist(t, tick(beat+1)) > tol/2 {
				return Pattern{}, false
			}
			before := a.Hits[i-1].At
			p.Expected = before + (a.Hits[i].At-before)/2
			p.At = p.Expected
			beat++
		}
		beat++
	}
	return p, p.Expected > 0 && e.inspect(&p, a.Hits, tol, check)
}

// Check the weak candidates as well as the reported ones. A sound may be
// softer than before, or hidden under something loud. In either case leave
// the gap unreported. Quiet is evidence only inside audio actually decoded.
func (e Evidence) inspect(p *Pattern, examples []Onset, tol int, check Recheck) bool {
	left, right := p.Expected-tol, p.Expected+tol+100
	if left < e.Start || right > e.End {
		return false
	}
	lo, hi := (left-e.Start+e.Lead)/10, (right-e.Start+e.Lead+9)/10
	if hi > len(e.Level) || hi <= lo || slices.Contains(e.Level[lo:hi], byte(unheard)) {
		return false
	}
	weakest := examples[0].Peak
	for _, sample := range examples {
		weakest = min(weakest, sample.Peak)
	}
	other := 0
	disjoint := true
	for _, o := range e.Events {
		if dist(o.At, p.Expected) > tol {
			continue
		}
		// A faint attack or sudden wash of noise is ambiguous. A claim
		// of a change needs a distinct, well-resolved foreground sound.
		if other != 0 || o.Rise < 20 || int(o.Peak) < int(weakest)-8 || diffuse(o.Print) {
			return false
		}
		candidate := signatureOf(o)
		// An overlapping attack can briefly drown out a response.
		// Include any clear tones that emerge in the decay.
		audible := o.Ringing
		if len(o.Peaks) == 6 {
			audible = append(slices.Clone(audible), o.Peaks[3:]...)
			slices.Sort(audible)
			audible = slices.Compact(audible)
		}
		// The first member need not be representative. A quiet response
		// may sound much more like a later one in the same series.
		for _, example := range examples {
			ref := signatureOf(example)
			// A second sound can hide most of the reply. Two resonances
			// moving together still count against declaring a change.
			limit := .42
			x, y := o.Ringing, example.Ringing
			if min(len(x), len(y)) >= 3 && !alignedPeaks(audible, y, 2) {
				// No common shift explains even two of the clear peaks.
				// Unrelated tones may still light up nearby broad bands.
				limit = .80
			} else {
				disjoint = false
				if sameResonances(x, y) {
					return false
				}
			}
			if similarity(&candidate, &ref, limit) >= limit {
				return false
			}
		}
		other = o.At
	}
	q := Probe{At: p.Expected, tolerance: tol, examples: examples, quiet: other == 0, disjoint: other != 0 && disjoint}
	if check != nil && check(q) {
		return false
	}
	p.Other = other
	return p.Other != 0 || int(slices.Max(e.Level[lo:hi]))+15 < int(weakest)
}
