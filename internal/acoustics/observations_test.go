package acoustics

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
)

// No trained weights, known names or example times go into detection.
func observe(s *scene) (Evidence, Recheck) {
	audio := s.audio()
	mono := audio.mono()
	db, n := hearing.Spectrum(mono)
	return audio.Detail(audio.Observe(0, db, n, audio.Strikes())), func(q Probe) bool {
		return q.SimilarNear(db, n, 0, audio)
	}
}

func sequences(m []Match) (out [][]int) {
	for _, g := range m {
		var times []int
		for _, o := range g.Hits {
			times = append(times, o.At)
		}
		out = append(out, times)
	}
	return out
}

func machine(missing int, other bool) *scene {
	s := newScene(15)
	s.noise(0.001)
	for i, at := range []float64{0.6, 2.1, 4.2, 6.7, 9.1, 12.7} {
		s.add(at, 0.12, 0.14+0.03*float64(i), -0.8, knock(782+float64(i)))
		if missing == i {
			if other {
				s.add(at+0.43, 0.18, 0.3, 0, knock(1932))
			}
			continue
		}
		// Every hum is slightly different and lasts into the next part
		// of the scene. The pitches and gains are not lookup keys.
		s.add(at+0.43+0.003*float64(i%2), 0.66, 0.12+0.01*float64(i), 0.75, func(t float64) float64 {
			return math.Sin(2*math.Pi*(318+float64(i)+17*t)*t) + 0.4*math.Sin(2*math.Pi*1288*t)
		})
	}
	return s
}

func TestRememberUnlabelledSounds(t *testing.T) {
	e, check := observe(machine(5, false))
	hits := Matches(e.Merge(nil))
	t.Log(sequences(hits))
	patterns := e.Patterns(hits, check)
	if len(patterns) != 1 || patterns[0].Count != 5 || dist(patterns[0].Expected, 13130) > 25 || patterns[0].Other != 0 {
		t.Fatalf("want five click/hum pairs and a gap, got %+v", patterns)
	}
	early, late := e.Within(0, 11600), e.Within(11600, 15000)
	if found := late.Patterns(Matches(late.Merge(nil)), check); len(found) > 0 {
		t.Fatalf("a single click proves nothing: %v", found)
	}
	p := late.Patterns(Matches(late.Merge(early.Events)), check)
	if len(p) != 1 || p[0].Expected != patterns[0].Expected {
		t.Fatalf("missing response across calls: %+v", p)
	}
	if got := sequences(Matches(e.Merge(slices.Concat(e.Events, late.Events, early.Events)))); fmt.Sprint(got) != fmt.Sprint(sequences(hits)) {
		t.Fatalf("listened twice: %v", got)
	}
	if got := sequences(Matches(early.Merge(late.Events))); fmt.Sprint(got) != fmt.Sprint(sequences(hits)) {
		t.Fatalf("reverse order: %v", got)
	}
}

func TestNoClaimPastAudioOrUnderNoise(t *testing.T) {
	e, check := observe(machine(5, false))
	for _, end := range []int{12900, 13130, 13200} {
		part := e.Within(0, end)
		for _, p := range part.Patterns(Matches(part.Merge(nil)), check) {
			if p.Expected != 0 {
				t.Fatalf("predicted outside coverage: %v", p)
			}
		}
	}
	var probes int
	veto := func(q Probe) bool {
		probes++
		if len(q.examples) < 3 {
			t.Error("a quiet response needs every available example")
		}
		return true
	}
	for _, p := range e.Patterns(Matches(e.Merge(nil)), veto) {
		if p.Expected != 0 {
			t.Fatal("reported a gap despite a possible quiet recurrence")
		}
	}
	if probes != 1 {
		t.Fatalf("expected one selective recheck, got %d", probes)
	}
	clear(e.Level[1300:1330])
	for i := 1300; i < 1330; i++ {
		e.Level[i] = 84
	}
	for _, p := range e.Patterns(Matches(e.Merge(nil)), check) {
		if p.Expected != 0 {
			t.Fatalf("claimed an absence under a louder sound: %v", p)
		}
	}
	e, check = observe(machine(5, true))
	p := e.Patterns(Matches(e.Merge(nil)), check)
	if len(p) != 1 || dist(p[0].Other, 13130) > 25 {
		t.Fatalf("a different sound instead: %+v, %v", p, sequences(Matches(e.Merge(nil))))
	}
	for _, p := range e.Patterns(Matches(e.Merge(nil)), veto) {
		if p.Other != 0 || p.Expected != 0 {
			t.Fatalf("a possible quiet recurrence left a change behind: %+v", p)
		}
	}
}

func TestQuietResponseResemblesALaterExample(t *testing.T) {
	s := newScene(1)
	s.add(.5, .15, .005, 0, knock(1230))
	db, n := hearing.Spectrum(s.audio().mono())
	spec := spectrum{db, n}
	p, _ := spec.print(50, spec.background(50))
	first := Onset{Peak: 80, Print: make([]byte, len(p))}
	first.Print[0] = 220
	later := Onset{Peak: 77, Print: p}
	check := func(q Probe) bool {
		return q.SimilarNear(db, n, 0, nil)
	}
	if check(Probe{At: 500, tolerance: 60, examples: []Onset{first}, quiet: true}) || !check(Probe{At: 500, tolerance: 60, examples: []Onset{first, later}, quiet: true}) {
		t.Fatal("missed a quiet match to the later example")
	}
	e := Evidence{End: 1000, Level: make([]byte, 100)}
	if e.inspect(&Pattern{Expected: 500}, []Onset{first, later, later}, 60, check) {
		t.Fatal("claimed an absence without checking the full series")
	}
}

func TestFaintResonanceVetoesAGap(t *testing.T) {
	// The background hides the overall rise. Only one band around the
	// earlier 1 kHz tone changes, 500 ms into a newly decoded window.
	q := Probe{At: 8750, tolerance: 60, quiet: true, examples: []Onset{{Ringing: []uint16{1000}}}}
	db := slices.Repeat([]float32{-65}, 64*100)
	if !q.SimilarNear(db[:64*55], 64, 8250, nil) {
		t.Fatal("incomplete second listen allowed a gap")
	}
	for i := 50; i < 53; i++ {
		db[64*i+51] = -50
	}
	if q.SimilarNear(db, 64, 8250, nil) {
		t.Fatal("unrelated band suppressed a gap")
	}
	for i := 50; i < 53; i++ {
		db[64*i+22] = -54
	}
	if !q.SimilarNear(db, 64, 8250, nil) {
		t.Fatal("missed a quiet earlier resonance")
	}
}

func TestChangeNeedsSeparateResonances(t *testing.T) {
	// Different narrow peaks can have similar coarse spectra.
	ref := Onset{Peak: 76, Print: make([]byte, 192), Ringing: []uint16{500, 1000, 2000}}
	ref.Print[4] = 120
	hit := Onset{At: 600, Peak: 76, Rise: 36, Print: make([]byte, 192), Ringing: []uint16{630, 1120, 2430}}
	hit.Print[4], hit.Print[10] = 90, 80
	e := Evidence{End: 1200, Level: make([]byte, 120), Events: []Onset{hit}}
	samples := []Onset{ref, ref, ref}
	p := Pattern{Expected: 600}
	if !e.inspect(&p, samples, 55, func(q Probe) bool { return !q.disjoint }) || p.Other != 600 {
		t.Fatal("nearby bands hid a clear change")
	}
	// Two of the earlier resonances remain audible under a new sound.
	e.Events[0].Ringing = []uint16{503, 1006, 2430}
	if e.inspect(&Pattern{Expected: 600}, samples, 55, nil) {
		t.Fatal("called an overlapping reply a replacement")
	}
	// A second resonance only becomes clear in the tail.
	e.Events[0].Ringing = []uint16{503, 1120, 2430}
	e.Events[0].Peaks = []uint16{1120, 2430, 0, 1120, 1006, 0}
	if e.inspect(&Pattern{Expected: 600}, samples, 55, nil) {
		t.Fatal("ignored the original reply in the decay")
	}
}

func TestOverlappingResponse(t *testing.T) {
	// This brief strike usually gets a ringing reply. Try a replacement,
	// the original reply partly buried by it, and two of the old tones
	// already in the room before the replacement.
	for _, mode := range []string{"replacement", "overlap", "background"} {
		s := newScene(12)
		s.noise(.0005)
		familiar := func(sec float64) float64 {
			return math.Exp(-sec*22) * (math.Sin(2*math.Pi*720*sec) + .6*math.Sin(2*math.Pi*950*sec) + .4*math.Sin(2*math.Pi*5100*sec))
		}
		for i, tick := range []float64{.4, 1.8, 3.8, 5.1, 7.36, 9.82} {
			s.add(tick, .18, .28, 0, knock(1305))
			if i < 5 {
				s.add(tick+.43, .2, .17, 0, familiar)
				continue
			}
			s.add(tick+.40, .25, .18, 0, knock(454))
			if mode == "overlap" {
				s.add(tick+.43, .2, .014, 0, familiar)
			}
			if mode == "background" {
				s.add(tick-.5, .95, .014, 0, func(t float64) float64 { return math.Sin(2*math.Pi*720*t) + .6*math.Sin(2*math.Pi*950*t) })
			}
		}
		e, c := observe(s)
		p := e.Patterns(Matches(e.Merge(nil)), c)
		if len(p) != 1 || p[0].Count < 5 || (p[0].Other > 0) != (mode != "overlap") || (p[0].Expected > 0) != (mode != "overlap") {
			t.Errorf("%s gave %+v", mode, p)
		}
	}
}

func TestTwoFaintResonances(t *testing.T) {
	q := Probe{At: 500, tolerance: 60, quiet: true, examples: []Onset{{Ringing: []uint16{1000, 2350}}}}
	db := slices.Repeat([]float32{-65}, 64*100)
	for i := 50; i < 53; i++ {
		db[64*i+22], db[64*i+23] = -58, -58
	}
	if q.SimilarNear(db, 64, 0, nil) {
		t.Fatal("counted adjacent filters as two tones")
	}
	for i := 50; i < 53; i++ {
		db[64*i+37] = -58
	}
	if !q.SimilarNear(db, 64, 0, nil) {
		t.Fatal("missed two faint tones sounding together")
	}
}

func TestBriefReplyUnderNoise(t *testing.T) {
	q := Probe{At: 500, tolerance: 60, quiet: true, examples: []Onset{{Ringing: []uint16{1000, 2350}}}}
	db := slices.Repeat([]float32{-65}, 64*100)
	for i := 50; i < 52; i++ {
		db[64*i+22] = -56
		db[64*(i+3)+37] = -60
	}
	if q.SimilarNear(db, 64, 0, nil) {
		t.Fatal("two unrelated fluctuations hid a gap")
	}
	for i := 50; i < 52; i++ {
		db[64*i+37] = -60
	}
	if !q.SimilarNear(db, 64, 0, nil) {
		t.Fatal("missed a quieter resonance alongside a brief one")
	}
}

func TestVaryingImpactsWithSharedTones(t *testing.T) {
	// Two objects share their first two resonances. Strike each four
	// times, changing which resonance is loudest on every strike.
	s := newScene(9)
	s.noise(.0016)
	pitches := [2][5]float64{{414, 1149, 2610, 3750, 5250}, {414, 1149, 1940, 3100, 4870}}
	var want [2][]int
	for i, at := range []int{420, 1260, 2140, 3540, 4760, 5470, 6100, 7770} {
		want[i%2] = append(want[i%2], at)
		shift := .989 + float64(i/2)*.007
		s.add(float64(at)/1000, .29, .19, 0, func(u float64) float64 {
			var v float64
			for k, hz := range pitches[i%2] {
				gain := [...]float64{1, .22, .6, .22, .22}[(k+i/2)%5]
				v += gain * math.Exp(-u*float64(15+4*k)) * math.Sin(2*math.Pi*shift*hz*u+float64(i+k)*1.6)
			}
			return v
		})
	}
	e, _ := observe(s)
	got := sequences(Matches(e.Merge(nil)))
	slices.SortFunc(got, slices.Compare[[]int])
	if len(got) != 2 || !slices.Equal(got[0], want[0]) || !slices.Equal(got[1], want[1]) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestWeakAttacksDuringOtherSounds(t *testing.T) {
	s := newScene(3)
	s.noise(.002)
	s.add(0, 3, .12, 0, sine(246))
	s.add(1.3, 1.2, .01, 0, sine(2480))
	e, _ := observe(s)
	if len(e.Events) != 1 || dist(e.Events[0].At, 1300) > 20 || dist(e.Events[0].Hz, 2480) > 100 {
		t.Fatalf("new tone under a hum: %+v", e.Events)
	}
	// Several bands light up as a single decaying strike changes pitch.
	s = newScene(6)
	s.noise(.001)
	for i, at := range []float64{.5, 1.6, 2.7, 4.3} {
		s.add(at, .38, .16, 0, func(u float64) float64 {
			glide := float64(1200+300*i) * u
			w := 2 * math.Pi * u
			return math.Exp(-10*u) * (math.Sin(w*(800+glide)) + .55*math.Sin(w*(1600-.62*glide)) + .36*math.Sin(w*(4200+130*u)))
		})
	}
	e, _ = observe(s)
	var times []int
	for _, hit := range e.Events {
		times = append(times, hit.At)
	}
	if !slices.Equal(times, []int{500, 1600, 2700, 4300}) {
		t.Fatalf("decay counted as a separate attack: %v", times)
	}
}

func TestResonancesMoveTogether(t *testing.T) {
	ref := []uint16{500, 1400, 2700, 4100}
	shifted := []uint16{515, 1442, 2781, 4223}
	if !sameResonances(ref, shifted) || !sameResonances(shifted, ref) {
		t.Fatal("missed a common speed change")
	}
	for _, tones := range [][]uint16{{515, 1358, 2781, 3977}, {500, 1400, 2700, 4520}, {500, 1400}} {
		if sameResonances(ref, tones) || sameResonances(tones, ref) {
			t.Fatalf("insufficient agreement with %v", tones)
		}
	}
	more := []uint16{500, 820, 1400, 1920, 2700, 3240, 4100}
	if sameResonances(ref, more) || sameResonances(more, ref) || !sameResonances(more, more[:5]) {
		t.Fatal("ignored the proportions of the two sets of peaks")
	}
}

func TestBroadbandDetailMovesTogether(t *testing.T) {
	a, b := make([]uint64, 16), make([]uint64, 16)
	for i := range 8 {
		a[i], b[i+2] = 1<<i, 1<<i
	}
	if !sameBursts(a, b, .4) || !sameBursts(b, a, .4) {
		t.Fatal("missed a common 20 ms offset")
	}
	slices.Reverse(b)
	if sameBursts(a, b, .4) {
		t.Fatal("same bands at unrelated times")
	}
	if sameBursts([]uint64{255}, []uint64{255}, .4) {
		t.Fatal("accepted a single broadband impulse")
	}
}

func TestConflictingTailsNeedTwoClearMeasurements(t *testing.T) {
	a := Onset{Attack: []uint16{500, 1400, 2700}, Fade: []byte{20, 32, 24}}
	b := Onset{Attack: []uint16{507, 1389, 2690, 4100}, Fade: []byte{42, 0, 27, 44}}
	if differentFade(&a, &b) || differentFade(&b, &a) {
		t.Fatal("a masked tail was counted as a disagreement")
	}
	b.Fade[1] = 9
	if !differentFade(&a, &b) || !differentFade(&b, &a) {
		t.Fatal("three common pitches outweighed two clearly different decays")
	}
}

func TestRepeatedAttackAcrossPolarityChange(t *testing.T) {
	s := newScene(6)
	for i, at := range []float64{.5, 1.8, 3.3, 5.1} {
		s.add(at, .2, .17, 0, knock(782+float64(i)))
	}
	for i := 3 * rate; i < len(s.right); i++ {
		s.right[i] = -s.right[i]
	}
	e, _ := observe(s)
	groups := Matches(e.Merge(nil))
	if len(groups) != 1 || len(groups[0].Hits) != 4 {
		t.Fatalf("lost the second half of a stereo recording: %v", sequences(groups))
	}
}

func TestGlideRequiresTheWholeCurve(t *testing.T) {
	s := newScene(4)
	s.noise(.001)
	for i, slope := range []float64{3400, 3430, 1600} {
		s.add(.5+float64(i), .28, .18, 0, func(u float64) float64 {
			return math.Exp(-5*u) * math.Sin(2*math.Pi*u*(820+slope*u)+float64(i))
		})
	}
	e, _ := observe(s)
	var hits []Onset
	for _, o := range e.Events {
		if dist(o.At%1000, 500) < 30 {
			hits = append(hits, o)
		}
	}
	if len(hits) != 3 {
		t.Fatalf("detected %d of three sweeps", len(hits))
	}
	a, b, c := hits[0], hits[1], hits[2]
	if ok, conflict := glides(a, b, false); !ok || conflict {
		t.Errorf("same sweep with new phase and speed: %v vs %v", a.Glide, b.Glide)
	}
	for _, pair := range [][2]Onset{{a, c}, {c, a}} {
		x, y := pair[0], pair[1]
		if ok, conflict := glides(x, y, false); ok || !conflict {
			t.Errorf("same start, different path: %v vs %v", x.Glide, y.Glide)
		}
		// Even an identical coarse spectrum cannot override a disagreement.
		x.Print = y.Print
		p, q := signatureOf(x), signatureOf(y)
		if compatible(&p, &q, 1) {
			t.Error("an average hid the difference in pitch motion")
		}
	}
	if ok, conflict := glides(a, Onset{}, false); ok || conflict {
		t.Error("missing pitch is not evidence")
	}
}

func TestSweepBetweenFrames(t *testing.T) {
	// A sweep that reverses direction, then the same curve sampled 5 ms later.
	a := []byte{63, 75, 85, 93, 99, 103, 105, 105, 103, 99, 93, 85, 75, 63}
	b := make([]byte, len(a))
	for i := range len(a) - 1 {
		b[i] = (a[i] + a[i+1]) / 2
	}
	for _, p := range [][2][]byte{{a, b}, {b, a}} {
		if ok, conflict := glides(Onset{Glide: p[0]}, Onset{Glide: p[1]}, false); !ok || conflict {
			t.Error("half-frame shift lost the common sweep")
		}
	}
	x, y := Onset{Glide: a, Rise: 36}, Onset{Glide: b, Rise: 34, Offset: -5}
	if ok, conflict := glides(x, y, false); !ok || conflict {
		t.Error("ignored the precise start within a frame")
	}
	y.Offset = 4
	if ok, conflict := glides(y, x, false); ok || !conflict {
		t.Error("shifted the curve past a clear start")
	}

	e := Evidence{End: 2000, Level: make([]byte, 200), Events: []Onset{
		{At: 350}, {At: 1000, Glide: slices.Concat(a, b)},
	}}
	e.Unheard(1250, 1300)
	if len(e.Events) != 1 || e.Events[0].At != 350 {
		t.Fatal("the end of the sweep crossed a packet hole")
	}
}

func TestQuieterBandsSeparateScrapes(t *testing.T) {
	// All seven scrapes share the same loud low resonance. Each is
	// excited with independent noise at a different volume.
	s := newScene(8)
	s.noise(.001)
	for i, high := range []float64{1500, 2800, 3800, 1500, 2800, 3800, 1500} {
		var a, b [2]float64
		s.add(.4+float64(i), .25, .02+.003*float64(i), 0, func(u float64) float64 {
			var out float64
			for j, hz := range []float64{230, high} {
				c := 1.86 * math.Cos(2*math.Pi*hz/rate)
				a[j], b[j] = s.random.NormFloat64()+c*a[j]-.93*.93*b[j], a[j]
				out += a[j]
			}
			return out * math.Min(1, u*500) * math.Exp(-11*u)
		})
	}
	e, _ := observe(s)
	groups := Matches(e.Merge(nil))
	if len(groups) != 3 || len(groups[0].Hits) != 3 {
		t.Fatalf("want three separate textures: %v", sequences(groups))
	}
	for _, g := range groups {
		for _, h := range g.Hits[1:] {
			if (h.At/1000)%3 != (g.Hits[0].At/1000)%3 {
				t.Fatalf("joined scrapes with different upper bands: %v", sequences(groups))
			}
		}
	}
}

// Fresh noise through two resonant cavities with small changes to
// pressure, volume and pitch on every occurrence.
func puffScene(seed uint64, positive bool) *scene {
	s := newScene(10)
	s.noise(.0012)
	rng := rand.New(rand.NewPCG(seed, 124))
	for i := range 10 {
		k := i
		if positive && i%2 == 0 && i != 8 {
			k = 0
		}
		m := rand.New(rand.NewPCG(seed+1142, uint64(7+k)))
		x := make([]float64, rate/3)
		rise, fall := .004+.005*m.Float64(), 8+12*m.Float64()
		fall *= .9 + .2*rng.Float64()
		for j := range x {
			t := float64(j) / rate
			x[j] = rng.NormFloat64() * (1 - math.Exp(-t/rise)) * math.Exp(-t*fall)
		}
		for _, hz := range []float64{600 + 920*m.Float64(), 2400 + 2300*m.Float64()} {
			speed := .988 + .024*rng.Float64()
			freq := hz * speed / rate
			width := math.Exp(-math.Pi * freq / (4 + 3*m.Float64()))
			c := 2 * width * math.Cos(2*math.Pi*freq)
			var a, b, u, v float64
			for j, sample := range x {
				a, b, u, v = sample-v+c*a-width*width*b, a, sample, u
				x[j] = a
			}
		}
		p := 0.
		for _, y := range x {
			p = math.Max(p, math.Abs(y))
		}
		gain := (.15 + .18*rng.Float64()) / p
		for j, v := range x {
			pos := rate*i + rate/4 + j
			s.left[pos] += float32(gain * v)
			s.right[pos] += float32(gain * v)
		}
	}
	return s
}

func TestPuffsWithSimilarSpectra(t *testing.T) {
	for _, positive := range []bool{false, true} {
		found := 0
		for seed := range 10 {
			e, _ := observe(puffScene(uint64(seed), positive))
			groups := Matches(e.Merge(nil))
			for _, g := range groups {
				for _, o := range g.Hits {
					if !positive || o.At/1000%2 != 0 || o.At >= 8000 {
						t.Errorf("different puffs grouped in scene %d: %v", seed, sequences(groups))
					}
				}
				found += len(g.Hits) * (len(g.Hits) - 1) / 2
			}
		}
		if positive && found < 30 {
			t.Errorf("linked only %d of 60 pairs", found)
		}
	}
}

func TestScrapeWithChangingBrightness(t *testing.T) {
	// All the scrapes have the same mean spectrum. The high end
	// dies away first in one, the low end in the other.
	profile := func(gain, tilt float64) Onset {
		s := spectrum{make([]float32, 40*64), 64}
		for i := range s.db {
			s.db[i] = -70
		}
		for t := range 20 {
			for k := range 64 {
				fall := 1 + tilt*(float64(k)-31.5)
				s.db[(t+11)*64+k] = float32(gain - (float64(t)-9.5)*fall)
			}
		}
		noise, contour := s.noiseProfile(10, s.background(10), 30)
		return Onset{Noise: noise, Contour: contour}
	}
	first, second, other := profile(-22, .015), profile(-33, .015), profile(-22, -.015)
	if len(first.Noise) == 0 || weakNoiseGroup([]Onset{first, second}, true) {
		t.Fatal("lost the same scrape at a lower volume")
	}
	if !differentNoise(&first, &other, false) || !differentNoise(&other, &first, false) {
		t.Fatal("lost the direction of the change in brightness")
	}
}

func scrapeBands(at int, fall, tilt float64, response func(float64) float64) Onset {
	s := spectrum{make([]float32, 40*noiseBands), noiseBands}
	for i := range s.db {
		s.db[i] = -90
	}
	for i := range 20 {
		for k := range noiseBands {
			band := float64(k) - 31.5
			level := -32 + response(band)
			s.db[(i+11)*noiseBands+k] = float32(level - (float64(i)-9.5)*(fall+tilt*band))
		}
	}
	bg := s.background(10)
	p, hz := s.print(10, bg)
	n, c := s.noiseProfile(10, bg, 35)
	return Onset{At: at, Rise: 35, Print: p, Hz: hz, Foreground: s.foreground(10), Noise: n, Contour: c}
}

// Gently tilting the microphone response preserves the bends in
// the spectrum and the relative speed at which each band fades.
func TestScrapeThroughDifferentMicrophones(t *testing.T) {
	scrape := func(at int, eq, fall, tilt, shift float64) Onset {
		return scrapeBands(at, fall, tilt, func(k float64) float64 {
			return eq*k + 6*math.Cos((k-shift)*math.Pi/10)
		})
	}
	a := scrape(700, -.08, .85, .005, 0)
	b := scrape(1700, .12, .85, .005, 0)
	c := scrape(2700, .08, .85, -.005, 0)
	d := scrape(3700, -.08, .85, .005, 1.5)
	groups := Matches([]Onset{a, b, c, d})
	if len(groups) != 1 || len(groups[0].Hits) != 2 || groups[0].Hits[0].At != a.At || groups[0].Hits[1].At != b.At {
		t.Errorf("want only the same fade and peaks: %v", sequences(groups))
	}
	// A slower, sustained scrape lacks a measurable fade. Two isolated
	// peaks change between occurrences, but the broad bands persist.
	a = scrape(700, -.08, .15, .005, 0)
	b = scrape(1700, .06, .15, .005, 0)
	c = scrape(2700, 0, .15, .005, 0)
	a.Peaks = []uint16{570, 0, 0, 630, 0, 0}
	b.Peaks = []uint16{2150, 0, 0, 914, 0, 0}
	c.Peaks = []uint16{830, 0, 0, 1230, 0, 0}
	groups = Matches([]Onset{a, b, c})
	if len(groups) != 1 || len(groups[0].Hits) != 3 {
		t.Errorf("lost a scrape when the narrow peaks moved: %v", sequences(groups))
	}
}

func TestMiddleScrapeCannotJoinTwoGroups(t *testing.T) {
	// The middle example matches either neighbour. A group that contains
	// both extremes would treat two different patterns of peaks as one.
	var events []Onset
	for i := range 18 {
		shift := []float64{0, -.7, .7}[i%3]
		events = append(events, scrapeBands(700+i*1000, .85, 0, func(k float64) float64 {
			return 2.2 * math.Cos((k-shift)*math.Pi/5)
		}))
	}
	groups := Matches(events)
	if len(groups) < 2 {
		t.Fatalf("expected separate groups: %v", sequences(groups))
	}
	var n int
	for _, g := range groups {
		var lower, higher bool
		for _, o := range g.Hits {
			switch (o.At / 1000) % 3 {
			case 1:
				lower = true
			case 2:
				higher = true
			}
			n++
		}
		if lower && higher {
			t.Fatalf("joined both extremes: %v", sequences(groups))
		}
	}
	if n != len(events) {
		t.Errorf("lost repeated scrapes: %v", sequences(groups))
	}
}

func TestQuietSecondTone(t *testing.T) {
	// All twelve impacts have the same dominant pitch. A second tone
	// 18 dB down changes with the material. Both pitches shift together.
	for _, materials := range []int{4, 12} {
		s := newScene(12)
		s.noise(.001)
		for i := range 12 {
			quiet := float64(1250 + 330*(i%materials))
			speed := 1 + .012*math.Sin(float64(i)*2)
			s.add(.25+float64(i), .13, .18, 0, func(t float64) float64 {
				phase := 2 * math.Pi * speed * t
				return math.Exp(-40*t) * (math.Cos(682*phase) + .12*math.Cos(quiet*phase+.2*float64(i)))
			})
		}
		e, _ := observe(s)
		marks := e.Merge(nil)
		groups := Matches(marks)
		if len(marks) != 12 || materials == 4 && len(groups) != 4 || materials == 12 && len(groups) != 0 {
			t.Fatalf("%d materials in %d impacts: %v", materials, len(marks), sequences(groups))
		}
		for _, g := range groups {
			if len(g.Hits) != 3 || g.Every != 4000 {
				t.Fatalf("grouped by the dominant tone alone: %v", sequences(groups))
			}
		}
	}
}

func TestSharedResonancesWithDifferentTails(t *testing.T) {
	strike := func(at int, extra uint16) Onset {
		hz := []uint16{330, 820, 2020, extra}
		return Onset{At: at, Rise: 30, Print: []byte{170, 134, 85},
			Attack: hz, Ringing: hz, Fade: []byte{36, 45, 21, 34}}
	}
	a, b := strike(500, 3400), strike(1500, 4400)
	if !differentFade(&a, &b) || !differentFade(&b, &a) {
		t.Error("three common peaks masked two distinct tails")
	}
	b.Fade[3] = 0
	if differentFade(&a, &b) {
		t.Error("a single missing tone can be an overlap")
	}
	b.Fade[1] = 27
	if !differentFade(&a, &b) {
		t.Error("missed the second difference in a shared tone")
	}
	b.Fade = nil
	if differentFade(&a, &b) {
		t.Error("no fade measured")
	}
}

func TestSweepDecayNeedsAStableLevel(t *testing.T) {
	// Same pitch at every instant. Only the time taken to fade differs.
	path := []byte{66, 71, 76, 80, 83, 85, 86, 86, 85, 83, 80, 76, 71, 66}
	slow := []byte{80, 80, 79, 79, 78, 78, 77, 77, 76, 76, 75, 75, 74, 74, 73, 73, 72, 72, 71, 71}
	fast := []byte{80, 79, 78, 77, 76, 75, 74, 73, 72, 71, 70, 69, 68, 67, 66, 65, 64, 63, 62, 61}
	a, b := Onset{Glide: path, GlideDrop: glideDrop(slow)}, Onset{Glide: path, GlideDrop: glideDrop(fast)}
	if ok, clash := glides(a, b, false); ok || !clash {
		t.Fatal("ignored different fades in a clean sweep")
	}
	fast[15] += 5
	b.GlideDrop = glideDrop(fast)
	if ok, clash := glides(a, b, false); !ok || clash || b.GlideDrop != 0 {
		t.Fatal("an interruption was mistaken for a different fade")
	}
}

func TestTexturePairNeedsBothSpectra(t *testing.T) {
	bands := func(x, y, z byte) []byte {
		row := func(gain byte) []byte { return slices.Repeat([]byte{gain, gain / 2, gain / 9, gain / 3}, 16) }
		return slices.Concat(row(x), row(y), row(z))
	}
	a := Onset{At: 250, Rise: 22, Foreground: bands(145, 120, 85)}
	b := Onset{At: 1810, Rise: 20, Foreground: bands(198, 155, 110)}
	if !convincingPair(a, b, .94, false) || convincingPair(a, b, .91, false) {
		t.Fatal("a common decay should corroborate a similar log spectrum")
	}
	if convincingPair(a, b, .94, true) {
		t.Fatal("a common decay alone qualified in a crowded recording")
	}
	if !convincingPair(a, b, 1, true) {
		t.Fatal("a very close pair was hidden among unrelated sounds")
	}
	steady := Onset{Foreground: bands(115, 115, 115)}
	b.Foreground = bands(85, 120, 145)
	if sameTexture(steady, steady, sameEnergy, .65) || convincingPair(a, b, .94, false) {
		t.Fatal("common colour with a steady or reversed envelope")
	}
	b.Foreground = append(slices.Clone(a.Foreground[1:]), a.Foreground[0])
	if convincingPair(a, b, .94, false) {
		t.Fatal("mismatched frequency bands")
	}
	b.Foreground = a.Foreground
	a.Ringing = []uint16{875, 1973}
	b.Ringing = []uint16{882, 1983}
	if convincingPair(a, b, .94, false) {
		t.Fatal("two coincident notes are insufficient")
	}

	clear, masked := bands(100, 0, 0), bands(100, 60, 0)
	loud := Onset{At: 500, Rise: 30, Print: clear, Foreground: clear}
	soft := Onset{At: 1300, Rise: 14, Print: masked, Foreground: masked}
	again := loud
	again.At = 2200
	if got := Matches([]Onset{loud, soft}); len(got) != 0 {
		t.Fatal("one partial match became a repeat")
	}
	if got := Matches([]Onset{loud, soft, again}); len(got) != 1 || len(got[0].Hits) != 3 {
		t.Fatal("lost the quieter occurrence in a series")
	}
}

func TestHistoryIncludesTheAcousticDetails(t *testing.T) {
	old := []Onset{{At: 810, Print: []byte{22, 30, 2}}}
	replay := Evidence{Events: slices.Clone(old)}
	if !replay.AlreadyIn(old) {
		t.Fatal("missed a replay")
	}
	for _, changed := range []Onset{
		{Attack: []uint16{}}, {Ringing: []uint16{510}}, {Fade: []byte{17}},
		{Foreground: []byte{5, 6, 3}}, {Bursts: []uint64{128, 2}}, {Flux: []uint64{12, 34}},
		{Glide: []byte{52, 55}},
		{Noise: []byte{23, 58, 124}}, {Contour: []byte{131, 164}}, {Offset: -3}, {GlideDrop: 5},
		{Pulses: []int{0, 15, 33}}, {Activity: 35}, {Reflections: []byte{5, 15, 2}},
	} {
		changed.At, changed.Print = old[0].At, old[0].Print
		e := Evidence{Events: []Onset{changed}}
		if e.AlreadyIn(old) || !e.AlreadyIn(e.Merge(old)) {
			t.Fatalf("new detail was lost: %+v", changed)
		}
	}
}

// Each tap has fresh excitation and slightly different reflection times.
// The room, when present, is identical for all ten sounds.
func hollowTaps(seed int, repeats, echo bool) *scene {
	s := newScene(10)
	s.noise(.0003)
	r := rand.New(rand.NewPCG(uint64(seed), 19))
	for i := range 10 {
		k := i
		if i%2 == 0 && i < 8 && repeats {
			k = 0
		}
		m := rand.New(rand.NewPCG(3867, uint64(k+1)))
		var x, v [1600]float64
		for j := range x {
			x[j] = r.NormFloat64() * math.Exp(-float64(j)/11)
		}
		for n := range 4 {
			gap := 19 + m.IntN(81)
			if n > 0 {
				gap += r.IntN(3) - 1
			}
			gain := .72 + .1*m.Float64()
			if n%2 == 0 {
				gain = -gain
			}
			z := x
			force := .7 + .3*r.Float64()
			for j := range z {
				if j >= gap {
					z[j] += gain * z[j-gap]
				}
				v[j] += z[j] * force
			}
		}
		for j, q := range v {
			if echo {
				for _, path := range []struct {
					delay     int
					amplitude float64
				}{{25, .48}, {70, -.33}, {155, .30}, {270, .35}} {
					if j >= path.delay {
						q += path.amplitude * v[j-path.delay]
					}
				}
			}
			t := 4000 + 16000*i + j
			s.left[t] += float32(q * .035)
			s.right[t] += float32(q * .035)
		}
	}
	return s
}

func TestHollowTaps(t *testing.T) {
	for _, echo := range []bool{false, true} {
		found := 0
		for seed := 1; seed <= 6; seed++ {
			for _, repeats := range []bool{false, true} {
				evidence, _ := observe(hollowTaps(seed, repeats, echo))
				hits := Matches(evidence.Merge(nil))
				for _, g := range hits {
					for _, o := range g.Hits {
						if !repeats || o.At > 6300 || dist(o.At%2000, 250) > 15 {
							t.Fatalf("unrelated taps joined with seed %d, echo %v: %v", seed, echo, sequences(hits))
						}
					}
					found += len(g.Hits) * (len(g.Hits) - 1) / 2
				}
			}
		}
		if found < 16 {
			t.Errorf("linked %d of 36 pairs with echo %v", found, echo)
		}
	}
}

func TestReflectionsNeedContext(t *testing.T) {
	o := Onset{Rise: 30, Foreground: make([]byte, 192), Print: make([]byte, 192)}
	o.Print[0] = 210
	for _, at := range []int{-1, 0, 6, 25} {
		x := make([]float32, 1024)
		x[39] = .5 // peak outside the measured spectrum
		if reflections(x, 16000, at, &o) != nil || reflections(x, 8000, at, &o) != nil {
			t.Fatal("measured reflections without a complete attack")
		}
	}
	for i := range o.Print {
		o.Print[i] = 120
	}
	click := make([]float32, 1024)
	click[96] = .6
	if reflections(click, 16000, 6, &o) != nil {
		t.Fatal("the initial click masked a continuing sound")
	}
	o.Reflections = make([]byte, 192)
	o.Reflections[38] = 255
	var v [8]signature
	for i := range v {
		v[i] = signatureOf(o)
	}
	prepareRoom(v[:4])
	if briefImpacts(&v[0], &v[1]) {
		t.Fatal("estimated a room from four taps")
	}
	prepareRoom(v[:])
	if direct, detail := reflectionScore(&v[0], &v[1]); direct < .99 || detail != 0 || clearReflections(&v[0], &v[1], .4) {
		t.Fatalf("shared echo confirmed a match: %g %g", direct, detail)
	}
}

func TestRhythmAndLookalikes(t *testing.T) {
	s := newScene(9)
	s.noise(0.002)
	for _, at := range []float64{0.5, 1.5, 2.5, 3.5, 5.5, 6.5} {
		s.add(at, 0.19, 0.35, -0.8, knock(1110))
	}
	// Same spectrum on the opposite side and a very different envelope
	// with the same dominant pitch. Neither belongs in the series.
	s.add(7, 0.19, 0.35, 0.9, knock(1110))
	s.add(7.7, 0.32, 0.2, -0.8, func(t float64) float64 { return math.Sin(2 * math.Pi * 1110 * t) })
	e, check := observe(s)
	groups := Matches(e.Merge(nil))
	if len(groups) != 1 || len(groups[0].Hits) != 6 || groups[0].Every != 0 {
		t.Fatalf("lookalikes or broken rhythm: %v", sequences(groups))
	}
	p := e.Patterns(groups, check)
	if len(p) != 1 || dist(p[0].Expected, 4500) > 12 {
		t.Fatalf("gap in rhythm: %+v", p)
	}
}

func TestMissingBeatNeedsASteadyClock(t *testing.T) {
	// Both series have one double interval. The second drifts far enough
	// that the middle of the long interval is a poor prediction.
	for _, tc := range []struct {
		times   []int
		missing bool
	}{
		{[]int{500, 1990, 3510, 6500, 8020, 9500}, true},
		{[]int{500, 3700, 5280, 6775, 8290}, false},
		{[]int{500, 3500, 5000, 6500, 8000}, true},
		{[]int{500, 3500, 5000, 6500, 9500}, false},
	} {
		e := Evidence{End: 10000, Level: make([]byte, 1000)}
		g := Match{}
		for _, at := range tc.times {
			g.Hits = append(g.Hits, Onset{At: at, Peak: 76})
		}
		p, ok := e.skipped(g, func(Probe) bool { return false })
		if ok != tc.missing {
			t.Errorf("%v gave %+v, %v", tc.times, p, ok)
		}
	}
}

func TestNoGapWithoutSamples(t *testing.T) {
	e, check := observe(machine(5, false))
	groups := Matches(e.Merge(nil))
	const near = 13130
	// The second half of a predicted response falls in a missing packet.
	e.Unheard(near+32, near+232)
	part := e.Within(1007, 14762).Within(12549, 14600)
	if part.Lead != 9 || !slices.Contains(part.Level, byte(unheard)) {
		t.Fatal("lost the original clock or the packet hole")
	}
	for _, p := range part.Patterns(groups, check) {
		if p.Expected != 0 || p.Other != 0 {
			t.Fatalf("claimed an exception without audio: %+v", p)
		}
	}
	e.Unheard(12420, 12690)
	for _, o := range e.Events {
		if o.At >= 12690 && o.At < 12810 {
			t.Fatal("return from a dropout counted as an onset")
		}
	}
}

func TestMovingHarmonics(t *testing.T) {
	// A coasting motor has two overtones that move with its dominant
	// tone. Its speed on each pass differs by up to 5% from the middle.
	for _, f := range []float64{425, 597, 812} {
		s := newScene(6)
		s.noise(.002)
		for i := range 5 {
			shift := .95 + .025*float64(i)
			phase := .83 * float64(i)
			s.add(.35+float64(i), .33, .16, 0, func(u float64) float64 {
				p := 2*math.Pi*f*shift*u*(1+u*.48) + phase
				x := math.Sin(p) + .65*math.Cos(2*p+phase) + .35*math.Sin(3*p+phase)
				return (x + .18*s.random.NormFloat64()) * (1 - math.Exp(-240*u)) * math.Exp(-3*u)
			})
		}
		e, _ := observe(s)
		g := Matches(e.Merge(nil))
		if len(g) != 1 || len(g[0].Hits) != 5 {
			t.Fatalf("at %.0f Hz, want just the five starts: %v", f, sequences(g))
		}
		for i, x := range g[0].Hits {
			if dist(x.At, 350+i*1000) > 5 {
				t.Errorf("a sweep crossing bands became a new attack at %d", x.At)
			}
		}
		a, b := g[0].Hits[1], g[0].Hits[2]
		if !movingPeaks(&a, &b) || !movingPeaks(&b, &a) {
			t.Fatal("missed a common pitch shift")
		}
		b.Peaks = slices.Clone(b.Peaks)
		b.Peaks[4] += 170
		if movingPeaks(&a, &b) || movingPeaks(&b, &a) {
			t.Fatal("different motion in the second harmonic")
		}
	}
}

func TestNeighbouringBands(t *testing.T) {
	// The strongest part of each broad peak moves just one band.
	peak := func(shift int) signature {
		p := make([]byte, 192)
		for i := range p {
			p[i] = 20
			if i%4 == shift {
				p[i] = 40
			}
		}
		return signatureOf(Onset{Print: p, Foreground: p})
	}
	a, b := peak(0), peak(1)
	if !compatible(&a, &b, similarity(&a, &b, recheckAt)) {
		t.Fatal("missed the shift to an adjacent band")
	}
	c := peak(1)
	clear(c.onset.Print[128:])
	if similarBands(&a, &c) {
		t.Fatal("smoothed over an absent tail")
	}
	p := make([]byte, 192)
	p[63], p[128] = 200, 200
	x := signatureOf(Onset{Print: p})
	if sm := x.smooth(); sm[64] != 0 || sm[127] != 0 {
		t.Fatal("smoothed across time slices")
	}
}

func TestManySimilarAttacks(t *testing.T) {
	// All these spectra have a broad, nearly flat top. One sound
	// rises in level, another moves each bump into a neighbouring dip.
	var events []Onset
	for i := range 26 {
		p := make([]byte, 3*noiseBands)
		for j := range p {
			shape := 7
			if (j/4)%2 == 0 {
				shape = -shape
			}
			level := 40
			switch i {
			case 24:
				level += (j/noiseBands - 1) * 19
			case 25:
				shape = -shape
			}
			p[j] = byte(level + shape)
		}
		events = append(events, Onset{At: i * 500, Rise: 28, Print: p})
	}
	g := Matches(events)
	if len(g) != 1 || len(g[0].Hits) != 25 || g[0].Hits[24].At != events[24].At {
		t.Fatalf("grouped by the common envelope: %v", sequences(g))
	}
	if sameSlopes(make([]byte, 192), make([]byte, 192), .90) || sameSlopes([]byte{3}, events[0].Print, .90) {
		t.Fatal("no spectral detail was available")
	}
}

func TestStereoAndTimeDoNotProveARepeat(t *testing.T) {
	var events []Onset
	for i, side := range []int8{0, -80, 80, -80, 80, -80, 80} {
		events = append(events, Onset{At: 1000 * i, Rise: 36, Pan: side, Print: []byte{43, 23, 10}})
	}
	groups := Matches(events)
	if len(groups) != 2 || len(groups[0].Hits) != 4 || len(groups[1].Hits) != 3 {
		t.Fatalf("joined opposite speakers: %v", sequences(groups))
	}
	e, _ := observe(machine(5, false))
	if gap := e.Within(720, 840); len(gap.Patterns(Matches(e.Merge(nil)), nil)) != 0 {
		t.Fatal("a slice between a pair contained neither sound")
	}
	s := Stretch{Start: 1.0, End: 2.0}
	if _, ok := s.Within(1.9, 3); ok {
		t.Fatal("short tail called a separate stretch")
	}
	if v, ok := s.Within(1.5, 3); !ok || v.Start != 0 || v.End != .5 {
		t.Fatalf("clipped stretch %v", v)
	}
}

func TestBroadbandBurstsNeedTheirOwnSpectralEvidence(t *testing.T) {
	// These have exactly the same envelope and spacing. Each contains
	// fresh noise and a different combination of resonances.
	s := newScene(9)
	s.noise(.001)
	for i := range 12 {
		hz := 350 + float64(i*167)
		s.add(.4+float64(i)*.67, .24, .18, 0, func(t float64) float64 {
			return math.Exp(-18*t) * (.55*math.Sin(2*math.Pi*hz*t) + .37*math.Sin(2*math.Pi*(3900-hz)*t) + .38*s.random.NormFloat64())
		})
	}
	e, _ := observe(s)
	if len(e.Events) < 12 {
		t.Fatalf("missing control onsets: %d", len(e.Events))
	}
	if repeats := Matches(e.Merge(nil)); len(repeats) > 0 {
		t.Fatalf("matched a common envelope: %v", sequences(repeats))
	}
}

func TestRapidContacts(t *testing.T) {
	// Each burst is a fresh excitation. One set of distractors has the
	// same resonances and different spacing, another the reverse.
	s := newScene(6)
	s.noise(.001)
	for i := range 6 {
		gaps := []int{0, 19, 44, 69}
		if i%3 == 1 {
			gaps = []int{0, 31, 49, 82}
		}
		for j, dt := range gaps {
			s.add(.35+float64(i)+float64(dt)/1000, .065, .16, 0, func(t float64) float64 {
				var v float64
				for k, hz := range []float64{810, 2320, 4780} {
					if i%3 == 2 {
						hz *= .72
					}
					v += math.Cos(2*math.Pi*hz*(1+.001*float64(i))*t + .2*float64(k+j+i))
				}
				return v * math.Exp(-160*t)
			})
		}
	}
	e, _ := observe(s)
	hits := e.Merge(nil)
	if len(hits) != 6 || !samePulses(hits[0].Pulses, hits[2].Pulses) || samePulses(hits[0].Pulses, hits[1].Pulses) {
		t.Fatal("missed the spacing within a click burst")
	}
	groups := Matches(hits)
	if len(groups) != 3 {
		t.Fatalf("got %v", sequences(groups))
	}
	for _, g := range groups {
		if len(g.Hits) != 2 || dist(g.Hits[1].At-g.Hits[0].At, 3000) > 3 {
			t.Fatalf("grouped by one clue alone: %v", sequences(groups))
		}
	}
}

func TestLastContactAgainstRinging(t *testing.T) {
	// The first two contacts and material agree. The third arrives
	// 13 ms later on alternate strikes. Vary the phase each time.
	check := func(second, third int, decay, noise float64) {
		t.Helper()
		s := newScene(6)
		s.noise(noise)
		for i := range 6 {
			for j, dt := range []int{0, second, third + 13*(i%2)} {
				s.add(.35+float64(i)+float64(dt)/1000, .065, .16, 0, func(u float64) float64 {
					var v float64
					for k, hz := range []float64{690, 971, 2190} {
						v += math.Cos(2*math.Pi*hz*u + .3*float64(k+j+i))
					}
					return v * math.Exp(-decay*u)
				})
			}
		}
		e, _ := observe(s)
		groups := Matches(e.Merge(nil))
		if len(groups) != 2 {
			t.Fatalf("want two patterns, got %v", sequences(groups))
		}
		for _, g := range groups {
			if len(g.Hits) != 3 || dist(g.Every, 2000) > 2 {
				t.Fatalf("mixed different last contacts: %v", sequences(groups))
			}
		}
	}
	check(23, 36, 150, .025)
	// A slower decay leaves the next two contacts just above the ringing.
	check(11, 22, 60, .001)
}

func TestBeatingIsOneStrike(t *testing.T) {
	// Excite both modes at once. The phase changes the apparent spacing
	// of the peaks, even though no second contact ever takes place.
	for _, tc := range []struct{ hz, fall float64 }{{1260, 30}, {1250, 14}} {
		s := newScene(6)
		s.noise(.001)
		for i := range 6 {
			s.add(.35+float64(i), .25, .19, 0, func(u float64) float64 {
				a := math.Cos(2 * math.Pi * 1200 * u)
				b := math.Cos(2*math.Pi*tc.hz*u + .4*float64(i))
				return math.Exp(-tc.fall*u) * (a + (.55+.08*float64(i))*b)
			})
		}
		e, _ := observe(s)
		hits := e.Merge(nil)
		if groups := Matches(hits); len(groups) != 1 || len(groups[0].Hits) != 6 {
			t.Fatalf("split one ringing sound at %g Hz: %v", tc.hz, sequences(groups))
		}
		for _, o := range hits {
			if len(o.Pulses) > 0 {
				t.Fatalf("interpreted beating as contacts at %d ms: %v", o.At, o.Pulses)
			}
		}
	}

}

func TestPartialBurst(t *testing.T) {
	// Keep the level, resonances and first two contacts identical.
	s := newScene(6)
	for i := range 6 {
		for _, dt := range []float64{0, .019, .045} {
			if i%2 == 1 && dt == .045 {
				continue
			}
			s.add(.35+float64(i)+dt, .065, .16, 0, func(u float64) float64 {
				return math.Exp(-160*u) * (math.Cos(2*math.Pi*810*u) + math.Cos(2*math.Pi*2320*u) + math.Cos(2*math.Pi*4780*u))
			})
		}
	}
	e, _ := observe(s)
	hits := e.Merge(nil)
	if len(hits) != 6 || len(hits[0].Pulses) != 3 || len(hits[1].Pulses) > 0 {
		t.Fatal("could not separate two and three contacts")
	}
	g := Matches(hits)
	if len(g) != 2 || len(g[0].Hits) != 3 || len(g[1].Hits) != 3 {
		t.Fatalf("grouped two and three contacts together: %v", sequences(g))
	}

	for _, series := range g {
		for i := 1; i < len(series.Hits); i++ {
			if dist(series.Hits[i].At-series.Hits[i-1].At, 2000) > 2 {
				t.Fatalf("grouped the wrong contacts: %v", sequences(g))
			}
		}
	}
	if differentPulses(&hits[0], &Onset{}) || differentPulses(&Onset{}, &hits[0]) {
		t.Error("an unmeasured gap vetoed a match")
	}
}

func TestQuietPeaksAcrossBands(t *testing.T) {
	// Below the level of a clear strike. Peaks cross the band centres
	// at different instants but each has a neighbour 20 ms either side.
	s := spectrum{make([]float32, 38*64), 64}
	for i := range s.db {
		s.db[i] = -36
	}
	for i := range 12 {
		s.row(13 + i)[3+i*4] += 5
	}
	a := s.bursts(12, s.background(12))
	if !sameBursts(a, a, .4) {
		t.Error("missed the changes just above the background")
	}
	for i := range 12 {
		s.row(13 + i)[3+i*4] -= 5
		s.row(15)[3+i*4] += 5
	}
	if b := s.bursts(12, s.background(12)); len(b) != 0 {
		t.Error("one click counted as several changes")
	}
}

func TestFewTonesNeedTheSameDecay(t *testing.T) {
	// Three measurements with one common pitch. The first is partly
	// masked and agrees poorly in the full spectrum.
	x := Onset{At: 350, Rise: 18, Attack: []uint16{900}, Ringing: []uint16{900}, Fade: []byte{23}, Print: []byte{100, 0, 0}}
	y, z := x, x
	y.At, y.Print, y.Fade = 1000, []byte{80, 60, 0}, []byte{25}
	z.At, z.Print, z.Fade = 2000, []byte{80, 60, 0}, []byte{24}
	if groups := Matches([]Onset{x, y, z}); len(groups) != 1 || len(groups[0].Hits) != 3 {
		t.Fatalf("missed the quiet strike: %v", sequences(groups))
	}
	// A lone pair must still meet the stricter rule.
	if groups := Matches([]Onset{x, y}); len(groups) > 0 {
		t.Fatal("one pitch alone established a pair")
	}
	for _, fade := range [][]byte{nil, {0}, {38}} {
		x.Fade = fade
		for _, g := range Matches([]Onset{x, y, z}) {
			if len(g.Hits) > 2 {
				t.Errorf("a missing or conflicting tail %v confirmed a third hit", fade)
			}
		}
	}
}

func TestPulseOriginIsRoundedOnce(t *testing.T) {
	a := []int{0, 19, 44, 66, 95}
	b := []int{0, 16, 41, 63, 92}
	if !samePulses(a, b) || !samePulses(b, a) {
		t.Fatal("a common offset and speed should explain the entire burst")
	}
	b[2] = 47
	if samePulses(a, b) || samePulses(b, a) {
		t.Error("explained two opposite offsets in the same burst")
	}
	a, b = []int{0, 19, 38, -55}, []int{0, 19, -38, 55}
	if samePulses(a, b) {
		t.Error("only two contacts were clear in both examples")
	}
}

func TestContinuousFlutterAtWindowEdge(t *testing.T) {
	// The next pulse in this buzz can land on either side of the
	// measurement window. Its count can't decide whether two sounds match.
	for _, period := range []float64{.012, .0135} {
		s := newScene(1)
		for i := range 18 {
			s.add(.35+float64(i)*period, .009, .18, 0, func(t float64) float64 {
				return math.Exp(-300*t) * math.Sin(2*math.Pi*2600*t)
			})
		}
		if contacts, _ := pulses(s.audio().mono(), rate, 350, &Onset{}); len(contacts) != 0 {
			t.Errorf("counted cycles in a steady buzz: %v", contacts)
		}
	}
}

func TestSeparateStrikesAndFaintContacts(t *testing.T) {
	s := newScene(1)
	for _, at := range []float64{.3, .36, .42} {
		s.add(at, .030, .25, 0, knock(2500))
	}
	if hit, _ := pulses(s.audio().mono(), rate, 300, &Onset{}); len(hit) > 0 {
		t.Fatalf("combined separate attacks into a single burst: %v", hit)
	}
	a, b := []int{0, 19, -34, 49, 72}, []int{0, 20, 35, -51, 74}
	if !samePulses(a, b) || !samePulses(b, a) {
		t.Fatal("discarded a corroborating quiet contact")
	}
	b[2] = 28
	if samePulses(a, b) || samePulses(b, a) {
		t.Fatal("missed an unexplained strong contact")
	}
}

func TestPulsingNoise(t *testing.T) {
	// Identical colour, onset and overall decay. One pulse train speeds
	// up, the other slows down. Each has a fresh noise waveform.
	s := newScene(9)
	var want [2][]int
	for i := range 8 {
		at := 400 + 1000*i
		want[i%2] = append(want[i%2], at)
		s.add(float64(at)/1000, .32, .16, 0, func(u float64) float64 {
			start, slope := 18., 48.
			if i%2 != 0 {
				start, slope = 27., -48.
			}
			phase := (start + slope*u/2) * u
			v := (1 + math.Cos(2*math.Pi*phase)) / 2
			return (v*v*v + .02) * math.Exp(-5*u) * s.random.NormFloat64()
		})
	}
	e, _ := observe(s)
	got := sequences(Matches(e.Merge(nil)))
	slices.SortFunc(got, slices.Compare[[]int])
	if len(got) != 2 || !slices.Equal(got[0], want[0]) || !slices.Equal(got[1], want[1]) {
		t.Fatalf("missed the two pulse rates: %v", got)
	}
}

func TestOneUncertainSweepCannotJoinOthers(t *testing.T) {
	// Both clear sweeps agree with a weak example, but their decays disagree.
	var hits []Onset
	for i, drop := range []byte{0, 14, 30} {
		hits = append(hits, Onset{At: 1000 * i, Rise: 36, Peak: 80, Print: slices.Repeat([]byte{80}, 192),
			Glide: []byte{82, 87, 92, 97, 102, 107, 112, 117, 122, 127, 132, 137, 142}, GlideDrop: drop})
	}
	for _, g := range Matches(hits) {
		if len(g.Hits) > 2 {
			t.Fatal("a hidden decay joined two incompatible sweeps")
		}
	}
}

func TestSpectralChanges(t *testing.T) {
	// Change the microphone response, volume envelope and onset time.
	// None of them by itself should explain a match.
	changes := func(tilt, level, detail, shift int) []uint64 {
		s := spectrum{db: make([]float32, 32*64), bands: 64}
		for i := range 32 {
			for j := range s.row(i) {
				x := -80 + tilt*(j/4-8)
				if i >= 8 {
					x += level + (i*i)%13
					if (i+j/2)%6 < 3 {
						x += detail
					}
				}
				s.row(i)[j] = float32(x)
			}
		}
		return s.flux(8+shift, s.row(0))
	}
	a := changes(0, 20, 8, 0)
	b := changes(2, 27, 8, 1)
	if score := fluxScore(a, b); score < .85 || score > 1 || score != fluxScore(b, a) {
		t.Fatalf("lost changes through a filter: %g", score)
	}
	for _, v := range [][]uint64{nil, a[:10], changes(0, 20, 0, 0), changes(0, -20, 8, 0)} {
		if score := fluxScore(a, v); score != 0 {
			t.Errorf("matched a common envelope or a masked band: %g", score)
		}
	}
	up := slices.Repeat([]uint64{0xffff00000000}, fluxFrames)
	down := slices.Repeat([]uint64{0xffff}, fluxFrames)
	if fluxScore(up, down) != 0 {
		t.Fatal("opposite changes agreed")
	}
}

func TestPositionInBurst(t *testing.T) {
	// Each strike excites the same material. Only the time after the
	// loud contact distinguishes a second or third, quieter tap.
	var hits []Onset
	for i, start := range []int{300, 1710, 3580, 4090} {
		for j, dt := range []int{0, 95 + i, 166 + 2*i} {
			rise := byte(15)
			if j == 0 {
				rise = 32
			}
			hits = append(hits, Onset{At: start + dt, Rise: rise, Print: []byte{80, 60, 55}})
		}
	}
	groups := Matches(hits)
	if len(groups) != 3 {
		t.Fatalf("expected three separate contacts: %v", sequences(groups))
	}
	for _, g := range groups {
		if len(g.Hits) != 4 {
			t.Fatalf("mixed different contacts: %v", sequences(groups))
		}
		k, _ := slices.BinarySearchFunc(hits, g.Hits[0].At, byTime)
		for i, o := range g.Hits {
			if o.At != hits[3*i+k%3].At {
				t.Fatalf("matched a tap in the wrong position: %v", sequences(groups))
			}
		}
	}

	// An unrelated louder sound just before the second occurrence
	// must not prevent a match.
	hits = []Onset{
		{At: 400, Rise: 35, Print: []byte{80, 0, 0}},
		{At: 1600, Rise: 30, Print: []byte{60, 50, 0}},
		{At: 1700, Rise: 14, Print: []byte{80, 0, 0}},
		{At: 2500, Rise: 31, Print: []byte{80, 0, 0}},
	}
	if groups := Matches(hits); len(groups) != 1 || len(groups[0].Hits) != 3 {
		t.Fatalf("unrelated onset hid a repeat: %v", sequences(groups))
	}
}

func TestCompetingRhythms(t *testing.T) {
	// The same material in two rhythms, then an unresolved strike.
	var hits []Onset
	for i := range 7 {
		taps := []int{0, 19, 42}
		if i%2 == 1 {
			taps = []int{0, 38, 86}
		}
		if i == 6 {
			taps = nil
		}
		hits = append(hits, Onset{At: 1000 * i, Rise: 36, Print: []byte{80, 65, 57}, Pulses: taps})
	}
	groups := Matches(hits)
	if len(groups) != 2 || len(groups[0].Hits) != 3 || len(groups[1].Hits) != 3 {
		t.Fatalf("assigned a strike without clear timing: %v", sequences(groups))
	}
}

// Make every filler unique. The candidate groups need to stand out
// against the full recording, including sounds with no repeats.
func longHistory() []Onset {
	var events []Onset
	for i := range 70 {
		p := make([]byte, 192)
		p[i+12] = 80
		events = append(events, Onset{At: 500 * i, Rise: 35, Print: p})
	}
	return events
}

func TestDistinctivePair(t *testing.T) {
	events := longHistory()
	a, b := &events[0], &events[len(events)-1]
	a.Print, b.Print = make([]byte, 192), make([]byte, 192)
	a.Print[0], b.Print[0], b.Print[1] = 80, 80, 30
	a.Flux = slices.Repeat([]uint64{0xffff}, fluxFrames)
	b.Flux = slices.Repeat([]uint64{0xff0f}, fluxFrames)
	if g := Standalone(Matches(events)); len(g) != 1 || len(g[0].Hits) != 2 {
		t.Fatalf("lost a distant pair: %v", sequences(g))
	}
	// Another sound has a different spectrum, but its bands move in
	// exactly the same way. That movement no longer confirms the pair.
	rival := &events[10]
	rival.Print = make([]byte, 192)
	rival.Print[0], rival.Print[2] = 80, 50
	rival.Flux = a.Flux
	if g := Standalone(Matches(events)); len(g) != 0 {
		t.Fatalf("a common change confirmed a weak pair: %v", sequences(g))
	}
}

func TestOutlyingStrike(t *testing.T) {
	events := longHistory()
	for _, i := range []int{0, 3, 7, 10, 12} {
		events[i].Print = make([]byte, 192)
		events[i].Print[0] = 80
		events[i].Flux = slices.Repeat([]uint64{0xffff}, fluxFrames)
	}
	// Only this one has dips where all the others have swells.
	events[7].Flux = slices.Repeat([]uint64{0xffff00000000}, fluxFrames)
	groups := Matches(events)
	if len(groups) != 1 || len(groups[0].Hits) != 4 || groups[0].Hits[2].At != 5000 {
		t.Fatalf("ignored a conflicting middle hit: %v", sequences(groups))
	}
	reverse := events[7].Flux
	events[7].Flux = nil
	if groups = Matches(events); len(groups) != 1 || len(groups[0].Hits) != 5 {
		t.Fatalf("treated a missing measurement as a conflict: %v", sequences(groups))
	}
	events[7].Flux = reverse
	// A quiet or distorted beat in a regular series mustn't create a gap.
	events[6], events[7] = events[7], events[6]
	events[9], events[10] = events[10], events[9]
	for i := range events {
		events[i].At = 500 * i
	}
	if groups = Matches(events); len(groups) != 1 || len(groups[0].Hits) != 5 || groups[0].Every != 1500 {
		t.Fatalf("broke a steady beat: %v", sequences(groups))
	}
}

func TestStandalone(t *testing.T) {
	events := longHistory()
	for k, i := range []int{0, 3, 8, 15} {
		p := make([]byte, 192)
		p[0] = 80
		p[k+1] = []byte{0, 32, 32, 34}[k]
		events[i].Print = p
	}
	// The fourth spectrum falls just outside the group. It is nearly
	// as close as the weakest member. Retain the group for sequence
	// checks but withhold it as a claim about the sound alone.
	groups := Matches(events)
	if len(groups) != 1 || len(groups[0].Hits) != 3 || len(Standalone(groups)) != 0 {
		t.Fatalf("failed to distinguish an ambiguous series: %v", sequences(groups))
	}
	events[15] = longHistory()[15]
	distinct := Matches(events)
	if len(distinct) != 1 || len(Standalone(distinct)) != 1 {
		t.Fatalf("lost a series with no close rival: %v", sequences(distinct))
	}
	all := slices.Concat(groups, distinct)
	if got := Standalone(all); len(got) != 1 || got[0].ambiguity != distinct[0].ambiguity || len(all[0].Hits) != 3 || all[0].ambiguity != groups[0].ambiguity {
		t.Fatal("display selection changed the evidence")
	}
}

func TestPrintProduct(t *testing.T) {
	rng := rand.New(rand.NewPCG(231, 882))
	for i := range 500 {
		n := 192
		if i%2 == 1 {
			n = rng.IntN(500)
		}
		x, y := make([]byte, n+i%16), make([]byte, n+15-i%16)
		x, y = x[i%16:], y[15-i%16:]
		var want int
		for j := range x {
			x[j], y[j] = byte(rng.Uint32()), byte(rng.Uint32())
			if i == 0 {
				x[j], y[j] = 255, 255
			}
			want += int(x[j]) * int(y[j])
		}
		if got := dot(x, y); got != float64(want) {
			t.Fatalf("product of %d bands = %g, want %d", n, got, want)
		}
	}
}

func TestPruningPreservesMatches(t *testing.T) {
	rng := rand.New(rand.NewPCG(1234, 112))
	for i := range 4000 {
		x, y := make([]byte, 192), make([]byte, 192)
		for j := range x {
			x[j] = byte(rng.Uint32())
			y[j] = byte(rng.Uint32())
			if i%3 == 0 || i%3 == 1 && j%4 != 0 {
				y[j] = x[j]
			}
		}
		a, b := signatureOf(Onset{Print: x}), signatureOf(Onset{Print: y})
		raw := similarity(&a, &b, 0)
		for _, threshold := range []float64{0.72, alikeEnough, pairOnly, raw} {
			if fast := similarity(&a, &b, threshold); raw >= threshold && fast != raw {
				t.Fatalf("pruned %.9f above %.9f", raw, threshold)
			}
		}
	}
}

func TestMatchingNeedsMoreThanOneDominantTone(t *testing.T) {
	first := []uint16{500, 1000, 3100, 520, 990, 3120}
	shift := []uint16{510, 980, 3115, 505, 1020, 3104}
	overlap := []uint16{500, 1000, 4750, 520, 990, 3117}
	different := []uint16{500, 1000, 4750, 520, 990, 4700}
	for _, peaks := range [][]uint16{nil, shift, overlap} {
		if differentPeaks(first, peaks) {
			t.Fatalf("rejected a single change: %v", peaks)
		}
	}
	if !differentPeaks(first, different) {
		t.Fatal("two shared tones outweighed a different resonance")
	}
}

func TestRecheckUnderChangingNoise(t *testing.T) {
	s := newScene(6)
	s.noise(.004)
	for i, at := range []float64{.50, 1.71, 3.04, 4.67} {
		// The sound behind each impact changes pitch and grows louder
		// as the impact fades. Each strike has a slightly different tuning.
		s.add(at-.25, .6, .08, 0, func(q float64) float64 {
			return (.6 + .4*math.Sin(19*q)) * math.Sin(2*math.Pi*float64(124+i*183)*q)
		})
		s.add(at, .25, .12, 0, func(q float64) float64 {
			t := q * (1 + float64(i)*.003)
			return math.Exp(-26*q) * (math.Sin(2*math.Pi*422*t) +
				.9*math.Sin(2*math.Pi*1773*t) + .8*math.Sin(2*math.Pi*3892*t))
		})
	}
	e, _ := observe(s)
	groups := Matches(e.Merge(nil))
	if len(groups) != 1 || len(groups[0].Hits) != 4 {
		t.Fatalf("lost impacts in the changing background: %v", sequences(groups))
	}
}

func TestMatchingDistinguishesHowLongAToneRings(t *testing.T) {
	s := newScene(6)
	for i, at := range []float64{.4, 1.24, 2.5, 3.11, 4.2, 5.4} {
		decay := []float64{12, 26}[i%2]
		s.add(at, .32, .15+.02*float64(i), 0, func(q float64) float64 {
			return math.Exp(-decay*q) * math.Sin(2*math.Pi*1140*q)
		})
	}
	e, _ := observe(s)
	groups := Matches(e.Merge(nil))
	if len(groups) != 2 {
		t.Fatalf("same pitch, two different decays: %v", sequences(groups))
	}
	for _, g := range groups {
		if len(g.Hits) != 3 || g.Hits[2].At-g.Hits[0].At < 3700 {
			t.Fatalf("mixed the two rings: %v", sequences(groups))
		}
	}
}

func TestRecheckRequiresIndependentEvidence(t *testing.T) {
	// Shared narrow peaks already present before the impact provide
	// no support, even if they are the loudest things in the recording.
	heard := make([][]peak, 6)
	heard[0] = []peak{{hz: 505, level: -14}}
	heard[2] = []peak{{hz: 1500, level: -16}}
	heard[5] = []peak{{hz: 500, level: -11}, {hz: 1500, level: -13}, {hz: 2200, level: -16}}
	if got, _ := newResonances(heard, 4); !slices.Equal(got, []uint16{2200}) {
		t.Fatal(got)
	}
	a := Onset{Rise: 30, Print: []byte{30, 20, 0, 0, 25, 0}, Attack: []uint16{420, 1700, 3210}}
	b := Onset{Rise: 30, At: 1200, Print: []byte{30, 20, 0, 0, 0, 25}, Attack: []uint16{421, 1690, 3205}}
	c := b
	c.At = 2800
	if got := Matches([]Onset{a, b}); len(got) != 0 {
		t.Fatalf("relaxed a lone pair: %v", got)
	}
	if got := Matches([]Onset{a, b, c}); len(got) != 1 || len(got[0].Hits) != 3 || got[0].Similarity >= alikeEnough {
		t.Fatalf("missed a series or inflated its similarity: %v", got)
	}
	for _, tones := range [][]uint16{nil, {420, 1700}, {420, 1700, 5100}, {420, 1700, 3210, 4600}} {
		c.Attack = tones
		if sameAttack(a, c) {
			t.Fatalf("accepted partial agreement with %v", tones)
		}
	}
	a.Attack, b.Attack = []uint16{}, []uint16{}
	if !sameAttack(a, b) {
		t.Fatal("missed matching attacks without clear tones")
	}
	clipped := a
	clipped.Attack = nil
	if sameAttack(clipped, b) {
		t.Fatal("a missing measurement was treated as a broadband sound")
	}
	clear, edge := Evidence{Events: []Onset{a}}, Evidence{Events: []Onset{clipped}}
	if clear.Merge(edge.Events)[0].Attack == nil || edge.Merge(clear.Events)[0].Attack == nil {
		t.Fatal("a clipped observation hid the measured attack")
	}
	b.Print[0], b.Print[1] = 0, 30
	if sameAttack(a, b) {
		t.Fatal("treated the absence of tones as a match")
	}
}

func BenchmarkMatches(b *testing.B) {
	e, _ := observe(machine(5, false))
	b.ReportAllocs()
	for b.Loop() {
		Matches(e.Merge(nil))
	}
}
