package acoustics

import (
	"cmp"
	"math"
	"slices"
)

// Evidence is what was actually heard, before naming, joining and limiting
// the number of lines to show. Times are milliseconds on the recording clock.
// The level of each 10 ms lets us distinguish quiet from unheard or masked.
type Evidence struct {
	Start, End int
	Lead       int // milliseconds of the first level bin before Start
	Level      []byte
	Events     []Onset
}

const unheard = 255 // outside the measured range of 0..100

// Isolated finds brief attacks louder than the surrounding two seconds.
// If there are other onsets nearby, require a full 10 dB of separation
// so ordinary beats and syllables stay together. Times are span-relative.
func (e Evidence) Isolated() []Strike {
	var out []Strike
	v := e.Level
	for i, o := range e.Events {
		t := (o.At - e.Start + e.Lead) / 10
		if t < 25 || t+65 > len(v) || slices.Contains(v[t-2:t+45], byte(unheard)) {
			continue
		}
		peak := int(slices.Max(v[t : t+6]))
		floor := int(max(slices.Max(v[max(0, t-200):t-2]), slices.Max(v[t+45:min(t+200, len(v))])))
		if peak < 46 || peak <= floor || peak+3 < int(slices.Max(v[t+6:t+45])) {
			continue
		}
		near := i > 0 && o.At-e.Events[i-1].At < 2000 || i+1 < len(e.Events) && e.Events[i+1].At-o.At < 2000
		if !near || peak >= floor+10 {
			out = append(out, Strike{At: float64(o.At-e.Start) / 1000, Rise: float64(o.Rise)})
		}
	}
	return out
}

// Unheard marks a hole in a freshly decoded track. The return of a signal
// after a dropout can look exactly like a sharp onset.
func (e *Evidence) Unheard(from, to int) {
	if to <= e.Start || from >= e.End || to <= from {
		return
	}
	start := e.Start - e.Lead
	lo, hi := max(0, (from-start)/10), min(len(e.Level), (to-start+9)/10)
	for i := lo; i < hi; i++ {
		e.Level[i] = unheard
	}
	// Include the 16 ms half-window and up to 5 ms of rounding on the
	// 10 ms clock. A moving tone can extend beyond the usual 20 frames.
	e.Events = slices.DeleteFunc(e.Events, func(o Onset) bool {
		return o.At-145 < to && o.At+max(225, 10*len(o.Glide)+15) > from
	})
}

// Onset describes the sound added to the mix. Print holds only changes in
// the spectrum. In particular it has no label, file name or catalogue ID.
type Onset struct {
	At          int
	Rise, Peak  byte
	Pan         int8
	Hz          int
	Print       []byte
	Attack      []uint16 // new resonances at 20 ms, nil if the background was not measured
	Peaks       []uint16 `json:",omitempty"` // clearest resonances at 40 and 100 ms
	Foreground  []byte   `json:",omitempty"` // amplitude added above the background
	Ringing     []uint16 `json:",omitempty"` // new peaks still present after 40 ms
	Fade        []byte   `json:",omitempty"` // steady drop of each clear tone in half dB
	Flux        []uint64 `json:",omitempty"` // dips and swells in 32 bands every 10 ms
	Bursts      []uint64 `json:",omitempty"` // bands peaking together at 10 ms resolution
	Glide       []byte   `json:",omitempty"` // moving peak in quarter bands, zero when unclear
	Offset      int8     `json:",omitempty"` // ms from the first glide frame to the strike
	Pulses      []int    `json:",omitempty"` // ms from first contact, negative for faint ones
	Activity    uint64   `json:",omitempty"` // possible contacts within 12 dB of peak
	Reflections []byte   `json:",omitempty"` // relative strength of short delays inside a strike
	GlideDrop   byte     `json:",omitempty"` // steady drop of a sweep in quarter dB per 100 ms
	Noise       []byte   `json:",omitempty"` // drop, change in tilt and smoothed spectrum, in quarter dB
	Contour     []byte   `json:",omitempty"` // fade, change in tilt and local spectral curvature in quarter dB
}

// Two impacts can light up the same broad bands but ring differently.
// Reuse the narrow peaks already measured for tones.
func (a *Audio) Detail(e Evidence) Evidence {
	if len(e.Events) == 0 {
		return e
	}
	_, heard := a.lines()
	mono := a.mono()
	e.Events = slices.Clone(e.Events)
	for i, o := range e.Events {
		first := (o.At - e.Start + 10) / 20
		hit := &e.Events[i]
		hit.Pulses, hit.Activity = pulses(mono, a.Rate, o.At-e.Start, hit)
		hit.Reflections = reflections(mono, a.Rate, o.At-e.Start, hit)
		hit.Attack, hit.Ringing = newResonances(heard, first)
		if len(hit.Attack) > 1 || len(hit.Pulses) > 0 || len(hit.Foreground) == 0 || len(hit.Reflections) > 0 {
			hit.Contour = nil
		}
		if len(hit.Attack) > 1 {
			// When several tones compete, the overall level need not follow
			// the decay of the one whose pitch we tracked.
			hit.GlideDrop = 0
			hit.Noise = nil
		}
		hit.Fade = fading(heard, first, hit.Attack)
		t := (o.At - e.Start + e.Lead) / 10
		if o.Rise < 20 || t < 8 || t+13 >= len(e.Level) {
			continue
		}
		background := int(slices.Max(e.Level[t-8 : t-2]))
		// A fading tail can be mostly background. Require two
		// clear measurements before keeping the finer comparison.
		peak := int(o.Peak)
		if background+24 > peak || int(e.Level[t+4]) < peak-13 || int(e.Level[t+10]) < max(peak-25, background+12) {
			continue
		}
		if first+5 >= len(heard) {
			continue
		}
		var peaks [6]uint16
		for j, frame := range []int{first + 2, first + 5} {
			row := heard[frame]
			for k, p := range row[:min(3, len(row))] {
				if p.level < row[0].level-12 {
					break
				}
				peaks[3*j+k] = uint16(math.Round(p.hz))
			}
		}
		if peaks[0] != 0 && peaks[3] != 0 {
			e.Events[i].Peaks = peaks[:]
		}
	}
	return e
}

const (
	slicesPerPrint  = 3
	printUnitsPerDB = 7
	maxOnsets       = 2048
)

type spectrum struct {
	db    []float32
	bands int
}

// SimilarNear checks every 10 ms around the expected response, even if
// no strike was detected. Inconclusive or missing audio vetoes a report.
func (q Probe) SimilarNear(db []float32, bands, start int, a *Audio) bool {
	at := q.At - start
	if bands <= 0 || at-q.tolerance < 0 || at+q.tolerance+60 > 10*(len(db)/bands) {
		return true
	}
	s := spectrum{db, bands}
	// Compare all earlier occurrences against one scan of the audio.
	// The first can be a poor example of a softer strike.
	refs := make([]signature, len(q.examples))
	var listen []bool
	if q.quiet {
		listen = make([]bool, bands)
	}
	for i, example := range q.examples {
		refs[i] = signatureOf(example)
		if !q.quiet {
			continue
		}
		for _, hz := range example.Ringing {
			k := int(math.Round(math.Log1p(float64(hz)/700)*float64(bands+1)/math.Log1p(8000./700))) - 1
			for b := max(0, k-1); b <= min(bands-1, k+1); b++ {
				listen[b] = true
			}
		}
	}
	limit := .72
	if q.disjoint {
		limit = .80
	}
	for t := max(3, (at-q.tolerance)/10); t <= min(len(db)/bands-6, (at+q.tolerance+9)/10); t++ {
		before := s.background(t)

		// A single familiar tone needs 8 dB of rise for 30 ms. Two
		// different bands together need an average of 6 dB each,
		// with a 1 dB penalty for a briefer, 20 ms measurement.
		var prior float32
		var recent [3]float32
		for k, active := range listen {
			// Adjacent filters can both hear a single tone.
			slot := k % len(recent)
			prior = max(prior, recent[slot])
			recent[slot] = 0
			if !active {
				continue
			}
			x, y := s.row(t)[k], s.row(t + 1)[k]
			if min(x, y) < -90 {
				continue
			}
			sustained := min(x, y, s.row(t + 2)[k]) - before[k]
			rise := min(8, max(sustained, (x+y)*.5-before[k]-1))
			if sustained >= 8 || rise+prior >= 12 {
				return true
			}
			recent[slot] = rise
		}
		p, _ := s.print(t, before)
		candidate := signatureOf(Onset{Print: p})
		for i := range refs {
			if similarity(&refs[i], &candidate, limit) >= limit {
				return true
			}
		}
	}
	return !q.quiet && q.underneath(a, at)
}

func (s spectrum) row(t int) []float32 {
	return s.db[t*s.bands:][:s.bands]
}

// Observe uses the same 10 ms mel rows as the recogniser. Each row describes
// a 32 ms window centred on its time. Padding beyond the real audio is ignored.
func (a *Audio) Observe(from float64, db []float32, bands int, strikes []Strike) Evidence {
	start := int(math.Round(1000 * from))
	e := Evidence{Start: start, End: start + int(math.Round(a.Seconds()*1000))}
	if a.Rate < 100 || a.length() == 0 {
		return e
	}
	// Power in dBFS plus 100. Average the channel powers, since even loud
	// sounds in opposite phase can be silent in the mono mix.
	n := a.length() * 100 / a.Rate
	e.Level = make([]byte, n)
	for t := range n {
		left, right := t*a.Rate/100, (t+1)*a.Rate/100
		power := 0.0
		for _, side := range a.Channels {
			for _, x := range side[left:right] {
				power += float64(x) * float64(x)
			}
		}
		e.Level[t] = byte(min(100, max(0, 100+math.Round(decibels(power/float64((right-left)*len(a.Channels)))))))
	}
	if bands <= 0 || len(db)/bands < n || n < 10 {
		return e
	}
	s := spectrum{db[:n*bands], bands}
	attacks := s.attacks(strikes, e.Level)
	// Keep a finite amount of evidence even for dense percussion or speech.
	if len(attacks) > maxOnsets {
		slices.SortStableFunc(attacks, func(x, y Strike) int { return cmp.Compare(y.Rise, x.Rise) })
		attacks = attacks[:maxOnsets]
		slices.SortFunc(attacks, func(x, y Strike) int { return cmp.Compare(x.At, y.At) })
	}
	for _, hit := range attacks {
		at := int(math.Round(hit.At * 1000))
		t := (at + 5) / 10
		if t < 3 || t+6 > n {
			continue
		}
		peak := slices.Max(e.Level[t:min(t+12, n)])
		if peak < 42 {
			continue
		}
		before := s.background(t)
		print, hz := s.print(t, before)
		if print == nil {
			continue
		}
		rise := byte(min(100, math.Round(hit.Rise)))
		glide := s.glide(t, before)
		var offset int8
		var drop byte
		if len(glide) != 0 {
			offset = int8(at - 10*t)
			if rise >= 20 {
				drop = glideDrop(e.Level[t+2 : t+22])
			}
		}
		// A scrape's strongest band may move. Measure the broad spectrum
		// even when a short part of it looks like a sweep.
		noise, contour := s.noiseProfile(t, before, rise)
		e.Events = append(e.Events, Onset{
			At: start + at, Rise: rise, Peak: peak,
			Pan: a.balance(t), Hz: hz, Print: print, Foreground: s.foreground(t),
			Flux: s.flux(t, before), Bursts: s.bursts(t, before),
			Glide: glide, Offset: offset, GlideDrop: drop, Noise: noise, Contour: contour,
		})
	}
	return e
}

// A soft start, especially a hum underneath other sounds, can be obvious
// in a small set of bands while barely changing the total volume. Keep such
// starts too. A millisecond strike, when available, has the better time.
func (s spectrum) attacks(strikes []Strike, level []byte) []Strike {
	all := slices.Clone(strikes)
	change := s.changes(level)
	next := 0
	for k, x := range change {
		if x < 16*16 || x <= slices.Max(change[k-5:k]) || x < slices.Max(change[k+1:k+6]) {
			continue
		}
		at := float64(k) * .01
		for next < len(strikes) && strikes[next].At < at-.065 {
			next++
		}
		if next < len(strikes) && strikes[next].At <= at+.065 {
			continue
		}
		all = append(all, Strike{At: at, Rise: 14})
	}
	slices.SortFunc(all, func(a, b Strike) int { return cmp.Compare(a.At, b.At) })
	return all
}

func (s spectrum) background(t int) []float32 {
	before := make([]float32, s.bands)
	first, last := max(0, t-12), t-2
	for j := first; j < last; j++ {
		for k, v := range s.row(j) {
			before[k] += v / float32(last-first)
		}
	}
	return before
}

// Measure only what rose above the preceding sound. A common floor relative
// to the peak removes gain while preserving an attack's pitch and decay.
func (s spectrum) print(t int, before []float32) ([]byte, int) {
	n := len(s.db) / s.bands
	var peak float32 = -100
	v := make([]float32, slicesPerPrint*s.bands)
	// Short, middle and trailing parts stay separate. A rising sweep and
	// the same sweep played backwards have the same average spectrum.
	for i, times := range [slicesPerPrint][2]int{{0, 4}, {4, 10}, {10, 20}} {
		row := v[i*s.bands:][:s.bands]
		for k := range row {
			row[k] = -100
		}
		for j := t + times[0]; j < min(n, t+times[1]); j++ {
			for k, x := range s.row(j) {
				row[k] = max(row[k], x)
				if i == 0 && x > before[k]+4 {
					peak = max(peak, x)
				}
			}
		}
	}
	if peak <= -90 {
		return nil, 0
	}
	p := make([]byte, len(v))
	var best float32
	bin := 0
	for i, x := range v {
		k := i % s.bands
		gain := min(1, max(0, (x-before[k]-2)/10))
		magnitude := min(36, max(0, 36+x-peak)) * gain
		p[i] = byte(math.Round(float64(magnitude * printUnitsPerDB)))
		if i < s.bands && magnitude > best {
			bin, best = k, magnitude
		}
	}
	if best < 10 {
		return nil, 0
	}
	// The common envelope alone makes unrelated bursts look alike.
	// Keep some of the decay, removing more only for a diffuse sound
	// whose energy is spread over at least a third of all the bands.
	removeFloor := func(thirds int) {
		for i := range slicesPerPrint {
			row := p[i*s.bands:][:s.bands]
			var total int
			for _, x := range row {
				total += int(x)
			}
			floor := byte(thirds * total / (3 * s.bands))
			for k, x := range row {
				row[k] = max(x, floor) - floor
			}
		}
	}
	removeFloor(2)
	if diffuse(p) {
		removeFloor(1)
	}
	hz := 700 * (math.Pow(1+8000.0/700, float64(bin+1)/float64(s.bands+1)) - 1)
	return p, int(math.Round(hz))
}

// A wide, nearly uniform rise can mask a quieter sound in any band.
func diffuse(p []byte) bool {
	return spread(p, 3)
}

func spread(p []byte, denominator int64) bool {
	var sum, energy int64
	for _, x := range p {
		sum += int64(x)
		energy += int64(x) * int64(x)
	}
	return denominator*sum*sum > int64(len(p))*energy
}

// Coarse left/right balance of the new energy. It can disprove a proposed
// match but is never evidence for one by itself.
func (a *Audio) balance(t int) int8 {
	if len(a.Channels) != 2 {
		return 0
	}
	added := func(x []float32) float64 {
		power := func(l, r int) float64 {
			lo, hi := max(0, l*a.Rate/100), min(len(x), r*a.Rate/100)
			total := 0.0
			for _, v := range x[lo:hi] {
				total += float64(v) * float64(v)
			}
			return total / float64(max(1, hi-lo))
		}
		return max(0, power(t, t+8)-power(t-10, t-2))
	}
	l, r := added(a.Channels[0]), added(a.Channels[1])
	return int8(math.Round(100 * (r - l) / (l + r + 1e-10)))
}

// Within is all and only the evidence in a requested range. The context
// used to measure a sound on its edge is not another observation.
func (e Evidence) Within(start, end int) Evidence {
	start, end = max(start, e.Start), min(end, e.End)
	if start >= end {
		return Evidence{}
	}
	i, _ := slices.BinarySearchFunc(e.Events, start, func(o Onset, t int) int { return cmp.Compare(o.At, t) })
	j, _ := slices.BinarySearchFunc(e.Events, end, func(o Onset, t int) int { return cmp.Compare(o.At, t) })
	base := e.Start - e.Lead
	lo, hi := (start-base)/10, min(len(e.Level), (end-base+9)/10)
	if lo > hi {
		lo = hi
	}
	return Evidence{Start: start, End: end, Lead: (start - base) % 10, Events: e.Events[i:j], Level: e.Level[lo:hi]}
}
