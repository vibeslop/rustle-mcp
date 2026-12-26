package acoustics

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

const rate = 16000

// scene is generated stereo sound whose contents are known to the sample.
type scene struct {
	left, right []float32
	random      *rand.Rand
}

func newScene(seconds float64) *scene {
	n := int(seconds * rate)
	return &scene{make([]float32, n), make([]float32, n), rand.New(rand.NewPCG(1, 2))}
}

func (s *scene) audio() *Audio { return &Audio{Rate: rate, Channels: [][]float32{s.left, s.right}} }

func TestMonoRescuesLocalCancellation(t *testing.T) {
	const n = rate / 100
	left, right := make([]float32, 7*n+13), make([]float32, 7*n+13)
	for i := range left {
		left[i] = .25
		switch i / n {
		case 0, 1:
			right[i] = .05
		case 2, 3, 4:
			right[i] = -.25
		default:
			right[i] = 0
		}
	}
	channels := [][]float32{left, right}
	got := Mono(channels, rate)
	for i, x := range got {
		if i < n || i >= 6*n {
			if x != (left[i]+right[i])*.5 {
				t.Fatalf("ordinary stereo at %d: %g", i, x)
			}
		}
		if i >= 3*n && i < 4*n && x != left[i] {
			t.Fatalf("lost inverted signal at %d", i)
		}
		if i > 0 && i != 2*n && i != 5*n && math.Abs(float64(x-got[i-1])) > .002 {
			t.Fatalf("abrupt change of mix at %d", i)
		}
	}
	if right[3*n] != -.25 || left[3*n] != .25 {
		t.Error("original stereo was changed")
	}
	if x := Mono([][]float32{left}, rate); &x[0] != &left[0] {
		t.Error("copied mono input")
	}
}

// add mixes in samples from f(seconds since at) for length seconds, at a place from -1 to 1.
func (s *scene) add(at, length, gain, place float64, f func(t float64) float64) {
	angle := (place + 1) * math.Pi / 4
	from := int(math.Round(at * rate))
	for i := range int(length * rate) {
		if from+i >= len(s.left) {
			break
		}
		v := gain * f(float64(i)/rate)
		s.left[from+i] += float32(v * math.Cos(angle))
		s.right[from+i] += float32(v * math.Sin(angle))
	}
}

// knock is a struck object: a few decaying resonances.
func knock(hz float64) func(float64) float64 {
	return func(t float64) float64 {
		return math.Exp(-t*40)*math.Sin(2*math.Pi*hz*t+0.7) + 0.6*math.Exp(-t*70)*math.Sin(2*math.Pi*hz*2.76*t+0.3) + 0.4*math.Exp(-t*110)*math.Sin(2*math.Pi*hz*5.4*t+0.5)
	}
}

// chords is steady music in the middle: a triad that changes every two seconds.
func chords(t float64) float64 {
	root := []float64{220, 174.6, 261.6, 196}[int(t/2)%4]
	v := 0.0
	for _, step := range []float64{1, 1.26, 1.5} {
		for h := 1.0; h <= 6; h++ {
			v += math.Sin(2*math.Pi*root*step*h*t) / h / h
		}
	}
	return v / 4 * min(1, 20*math.Mod(t, 2)+0.3)
}

func (s *scene) noise(gain float64) {
	low := 0.0
	for i := range s.left {
		// Pink enough: white noise with its lows raised.
		w := s.random.NormFloat64()
		low += 0.05 * (w - low)
		v := float32(gain * (0.5*w + 2*low))
		s.left[i] += v
		s.right[i] += v
	}
}

func TestBandsMatchIndependentFilters(t *testing.T) {
	// Lower sample rates leave one, two or three usable bands. The
	// highest usable one must pass everything above its lower edge.
	for _, rate := range []int{600, 2000, 8000, 16000, 44100, 48000} {
		x := make([]float32, rate/8+17)
		for i := range x {
			x[i] = float32(math.Sin(.71*float64(i)) + math.Cos(.046*float64(i)))
		}
		got := bands(x, rate)
		r := float64(rate)
		edges := []float64{0}
		for _, edge := range []float64{300, 1200, 4000} {
			if edge < .45*r {
				edges = append(edges, edge)
			}
		}
		if len(got) != len(edges) {
			t.Fatalf("%d Hz: %d bands", rate, len(got))
		}
		for j, band := range got {
			var high, low biquad
			if j > 0 {
				high = pass(true, edges[j], r)
			}
			if j+1 < len(edges) {
				low = pass(false, edges[j+1], r)
			}
			at := 0
			for i, value := range band {
				end := min(len(x), int(float64(i+1)*(r*step)))
				var sum float64
				for _, v := range x[at:end] {
					y := float64(v)
					if j > 0 {
						y = high.step(y)
					}
					if j+1 < len(edges) {
						y = low.step(y)
					}
					sum += y * y
				}
				if want := sum / float64(max(1, end-at)); math.Abs(value-want) > 1e-12 {
					t.Fatalf("%d Hz band %d ms %d: %g, want %g", rate, j, i, value, want)
				}
				at = end
			}
		}
	}
}

func TestStrikesInNoiseAndMusic(t *testing.T) {
	for _, background := range []string{"quiet", "noise", "music"} {
		s := newScene(30)
		var truth []float64
		for at := 1.0; at < 29; at += 0.45 + 0.5*s.random.Float64() {
			at = math.Round(at*rate) / rate
			truth = append(truth, at)
			s.add(at, 0.2, 0.3, 0, knock(500+1500*s.random.Float64()))
		}
		switch background {
		case "noise":
			s.noise(0.02)
		case "music":
			s.add(0, 30, 0.12, 0, chords)
			s.noise(0.001)
		}
		var errors []float64
		false_ := 0
		found := map[float64]bool{}
		for _, k := range s.audio().Strikes() {
			nearest := truth[0]
			for _, x := range truth {
				if math.Abs(x-k.At) < math.Abs(nearest-k.At) {
					nearest = x
				}
			}
			if e := math.Abs(nearest - k.At); e < 0.03 && !found[nearest] {
				found[nearest] = true
				errors = append(errors, 1000*e)
			} else {
				false_++
			}
		}
		slices.Sort(errors)
		if len(errors) == 0 {
			t.Fatalf("%s: none found", background)
		}
		t.Logf("%s: %d of %d found, %d false, median error %.1f ms, worst %.1f ms", background, len(errors), len(truth), false_, errors[len(errors)/2], errors[len(errors)-1])
		if float64(len(errors)) < 0.95*float64(len(truth)) || false_ > 2 || errors[len(errors)*9/10] > 4 {
			t.Errorf("%s: strikes are off", background)
		}
	}
}

func TestSteadySoundHasNoStrikes(t *testing.T) {
	s := newScene(20)
	s.noise(0.05)
	s.add(0, 20, 0.2, 0, func(t float64) float64 { return math.Sin(2 * math.Pi * 60 * t) })
	if got := s.audio().Strikes(); len(got) > 1 {
		t.Errorf("%d strikes in steady noise and hum: %v", len(got), got)
	}
}

// BS.1770 defines a 0 dBFS sine at 997 Hz in one channel as -3.01 LUFS.
func TestLoudnessMeetsTheStandard(t *testing.T) {
	for _, r := range []int{16000, 44100, 48000} {
		x := make([]float32, 5*r)
		for i := range x {
			x[i] = float32(math.Sin(2 * math.Pi * 997 * float64(i) / float64(r)))
		}
		one := &Audio{Rate: r, Channels: [][]float32{x, make([]float32, len(x))}}
		if got := one.Loudness(); math.Abs(got+3.01) > 0.1 {
			t.Errorf("%d Hz: %.2f LUFS, want -3.01", r, got)
		}
		both := &Audio{Rate: r, Channels: [][]float32{x, x}}
		if got := both.Loudness(); math.Abs(got) > 0.1 {
			t.Errorf("%d Hz: %.2f LUFS in both channels, want 0", r, got)
		}
	}
	// A pause as long as the sound doesn't change the reading.
	x := make([]float32, 10*rate)
	for i := range x[:5*rate] {
		x[i] = float32(0.1 * math.Sin(2*math.Pi*997*float64(i)/rate))
	}
	if got := (&Audio{Rate: rate, Channels: [][]float32{x}}).Loudness(); math.Abs(got+23.01) > 0.3 {
		t.Errorf("%.2f LUFS with a pause, want -23.01", got)
	}
}

func TestPlaceOverMusic(t *testing.T) {
	s := newScene(24)
	s.add(0, 24, 0.12, 0, chords)
	s.noise(0.002)
	worst := 0.0
	var places []float64
	for i := range 21 {
		place := -1 + 0.1*float64(i)
		places = append(places, place)
		s.add(1+float64(i)*1.07, 0.3, 0.3, place, knock(700+100*float64(i%5)))
	}
	a := s.audio()
	for i, want := range places {
		at := 1 + float64(i)*1.07
		got, ok := a.Place(at, at+0.3)
		if !ok {
			t.Errorf("nothing placed at %.2f", at)
			continue
		}
		worst = max(worst, math.Abs(got-want))
	}
	t.Logf("worst error %.2f on a scale from -1 to 1", worst)
	if worst > 0.15 {
		t.Error("sounds are placed wrongly")
	}
	if _, ok := (&Audio{Rate: rate, Channels: [][]float32{s.left}}).Place(1, 1.3); ok {
		t.Error("placed a sound in mono")
	}
	if _, ok := a.Place(0.6, 0.9); ok {
		t.Error("placed a sound where nothing began")
	}
}

func TestPitch(t *testing.T) {
	for _, hz := range []float64{60, 110, 440, 1000, 2093, 3136} {
		s := newScene(1)
		s.noise(0.005)
		s.add(0.2, 0.6, 0.3, 0, func(t float64) float64 {
			return math.Sin(2*math.Pi*hz*t) + 0.4*math.Sin(4*math.Pi*hz*t)
		})
		got, ok := s.audio().Pitch(0.2, 0.8)
		if cents := 1200 * math.Log2(got/hz); !ok || math.Abs(cents) > 5 {
			t.Errorf("%.0f Hz read as %.1f (%v)", hz, got, ok)
		}
	}
	for name, f := range map[string]func(float64) float64{
		"a glide": func(t float64) float64 { return math.Sin(2 * math.Pi * (300*t + 200*t*t)) },
		"chords":  func(t float64) float64 { return chords(t + 1.5) },
	} {
		s := newScene(1)
		s.add(0, 1, 0.3, 0, f)
		if got, ok := s.audio().Pitch(0, 1); ok {
			t.Errorf("%s has a steady pitch of %.0f Hz", name, got)
		}
	}
	s := newScene(1)
	s.noise(0.1)
	if got, ok := s.audio().Pitch(0, 1); ok {
		t.Errorf("noise has a pitch of %.0f Hz", got)
	}
	if Note(440) != "A4" || Note(261.63) != "C4" || Note(27.5) != "A0" {
		t.Error("notes are misnamed")
	}
}

// A voice's second repetition can lie on a slope that is almost straight, where the bottom of
// the curve is computed to be far away. Following it there once kept Rustle busy forever.
func TestPitchEndsOnASlope(t *testing.T) {
	diff := make([]float64, 291)
	for i := range diff {
		diff[i] = 1
	}
	diff[102], diff[103], diff[104] = 0.0112, 0.0110, 0.0112
	for i := range 9 {
		diff[202+i] = 0.05 + 0.005*float64(i) + 0.00001*float64(i*i)
	}
	done := make(chan float64, 1)
	go func() { done <- finer(diff, 103) }()
	select {
	case lag := <-done:
		if math.Abs(lag-103) > 1 {
			t.Errorf("a period of 103 samples became %f", lag)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still looking for the period")
	}
}

func TestRepeats(t *testing.T) {
	s := newScene(20)
	s.noise(0.002)
	s.add(0, 20, 0.05, 0, chords)
	for i := range 6 {
		s.add(1+0.5*float64(i), 0.2, 0.3+0.02*float64(i), 0, knock(600))
	}
	for _, at := range []float64{6, 6.9, 9.2} {
		s.add(at, 0.15, 0.4, 0, func(t float64) float64 { return math.Exp(-30*t) * s.random.NormFloat64() * 0.5 })
	}
	s.add(12, 0.2, 0.4, 0, knock(2100))
	a := s.audio()
	groups := a.Repeats(a.Strikes())
	if len(groups) != 2 || len(groups[0].At) != 6 || len(groups[1].At) != 3 {
		t.Fatalf("groups: %+v", groups)
	}
	if math.Abs(groups[0].Every-0.5) > 0.003 || groups[1].Every != 0 {
		t.Errorf("intervals %.3f and %.3f, want 0.5 and none", groups[0].Every, groups[1].Every)
	}
	d := a.Describe("knock", 0.97, 3.8, a.Strikes())
	if got, want := Timeline([]Sound{d}), "knock 0:01.00-0:03.8 x6 every 0.5s"; got != want {
		t.Errorf("described as %q, want %q", got, want)
	}
}

// Overlapping sounds read as lines whose times overlap, and a busy two minutes stays small.
func TestTimeline(t *testing.T) {
	got := Timeline([]Sound{
		{Label: "music", Start: 0.6, End: 118},
		{Label: "dog barking", Start: 12.04, End: 14.9, Strikes: 5, Every: 0.6, Place: "left"},
		{Label: "man speaking", Start: 5.5, End: 9.2},
		{Label: "man speaking", Start: 12, End: 31},
		{Label: "beep", Start: 20.11, End: 20.4, Hz: 1000},
		{Label: "glass breaking", Start: 33.02, End: 33.4, Guess: true, Place: "right"},
	})
	want := `music 0:01-1:58
man speaking 0:05.50-0:09.2, 0:12-0:31
dog barking 0:12.04-0:14.9 x5 every 0.6s left
beep 0:20.11 1000Hz
glass breaking? 0:33.02 right`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	random := rand.New(rand.NewPCG(3, 4))
	labels := []string{"man speaking", "woman speaking", "laughter", "applause", "door", "footsteps", "car horn", "glass breaking", "dog barking", "music", "engine", "typing"}
	var busy []Sound
	for i := range 60 {
		at := 120 * random.Float64()
		s := Sound{Label: labels[i%len(labels)], Start: at, End: at + 6*random.Float64()*random.Float64()}
		if i%4 == 0 {
			s.Strikes, s.Place = 2+i%5, "left"
		}
		busy = append(busy, s)
	}
	text := Timeline(busy)
	t.Logf("60 sounds in two minutes: %d characters\n%s", len(text), text)
	if len(text) > 1200 || strings.Count(text, "\n") != len(labels)-1 {
		t.Errorf("%d characters in %d lines", len(text), strings.Count(text, "\n")+1)
	}
}

func BenchmarkTwoMinutes(b *testing.B) {
	s := newScene(120)
	s.noise(0.01)
	for i := range 200 {
		s.add(0.5+0.59*float64(i), 0.2, 0.3, 0.5, knock(400+float64(i%7)*200))
	}
	a := s.audio()
	for b.Loop() {
		k := a.Strikes()
		a.Repeats(k)
		a.Loudness()
		fmt.Fprint(new(strings.Builder), a.Describe("knock", 10, 12, k))
	}
}

// Beeps under a louder, busier sound are counted right or not at all: a model acts on a
// wrong count.
func TestSteadyCount(t *testing.T) {
	const rate = 16000
	right := 0
	for n := 3; n <= 9; n++ {
		for _, every := range []float64{0.3, 0.7, 1.1} {
			x := make([]float32, int((float64(n)*every+2)*rate))
			random := rand.New(rand.NewPCG(uint64(n), uint64(every*10)))
			for i := range x {
				at := float64(i) / rate
				// Another sound's notes, at a pace of their own.
				x[i] = float32(0.04*math.Sin(2*math.Pi*330*at)*math.Exp(-6*math.Mod(at, 0.43))) + float32(0.004*random.NormFloat64())
				if since := at - 0.5; since >= 0 && since < float64(n)*every && math.Mod(since, every) < 0.15 {
					x[i] += float32(0.1 * math.Sin(2*math.Pi*880*at))
				}
			}
			a := &Audio{Rate: rate, Channels: [][]float32{x}}
			s := a.Describe("beep", 0.5, 0.5+float64(n-1)*every+0.15, a.Strikes())
			if s.Strikes == n {
				right++
			} else if s.Strikes != 0 {
				t.Errorf("%d beeps every %.1f s: counted %d every %.2f", n, every, s.Strikes, s.Every)
			}
		}
	}
	if right < 15 {
		t.Errorf("%d of 21 counted", right)
	}
}

// glide is a tone whose pitch goes from one value to another by equal steps in length seconds.
func glide(from, to, length float64) func(float64) float64 {
	bend := math.Log(to/from) / length
	return func(t float64) float64 {
		return math.Sin(2 * math.Pi * from * (math.Exp(bend*t) - 1) / bend)
	}
}

// ramped keeps a sound's edges from clicking.
func ramped(length float64, f func(float64) float64) func(float64) float64 {
	return func(t float64) float64 { return f(t) * min(1, t/0.01, (length-t)/0.01) }
}

func sine(hz float64) func(float64) float64 {
	return func(t float64) float64 { return math.Sin(2 * math.Pi * hz * t) }
}

func TestTones(t *testing.T) {
	hiss := func(s *scene) { s.add(0, 12, 0.01, 0, func(float64) float64 { return s.random.NormFloat64() }) }
	tell := func(s *scene) string {
		var out []string
		for _, c := range Chords(s.audio().Tones()) {
			line := fmt.Sprintf("%.1f-%.1f %s", c[0].Start, c[0].End, Pitch(c))
			if c[0].Shape == Steady && c[0].Strikes > 1 {
				line += fmt.Sprintf(" x%d every %.1f", c[0].Strikes, c[0].Every)
			}
			out = append(out, line)
		}
		return strings.Join(out, "; ")
	}
	for name, c := range map[string]struct {
		make func(*scene)
		want string
	}{
		"noise alone has none": {func(*scene) {}, ""},
		"a hum":                {func(s *scene) { s.add(2, 6, 0.1, 0, ramped(6, sine(311))) }, "2.0-8.0 311Hz"},
		"two notes at once":    {func(s *scene) { s.add(1, 2, 0.1, 0, ramped(2, sine(416))); s.add(1, 2, 0.1, 0, ramped(2, sine(518))) }, "1.0-3.0 416+518Hz"},
		"overtones aren't told": {func(s *scene) {
			s.add(1, 3, 0.1, 0, ramped(3, func(t float64) float64 { return sine(500)(t) + 0.5*sine(1000)(t) + 0.3*sine(1500)(t) }))
		}, "1.0-4.0 500Hz"},
		"what climbs": {func(s *scene) { s.add(1, 8, 0.1, 0, ramped(8, glide(300, 3000, 8))) }, "1.0-9.0 rising 300-2980Hz"},
		"what falls":  {func(s *scene) { s.add(1, 4, 0.1, 0, ramped(4, glide(2000, 500, 4))) }, "1.0-5.0 falling 1980-500Hz"},
		"a wail": {func(s *scene) {
			s.add(1, 9, 0.1, 0, ramped(9, func(t float64) float64 { return math.Sin(2*math.Pi*900*t - 900*math.Cos(2*math.Pi*t/3)) }))
		}, "1.0-10.0 wavering 600-1200Hz every 3s"},
		"beeps under something rising": {func(s *scene) {
			s.add(1, 9, 0.1, 0, ramped(9, glide(300, 3000, 9)))
			for i := range 6 {
				s.add(2+1.3*float64(i), 0.3, 0.1, 0, ramped(0.3, sine(1342)))
			}
		}, "1.0-10.0 rising 300-2980Hz; 2.0-8.8 1342Hz x6 every 1.3"},
	} {
		s := newScene(12)
		hiss(s)
		c.make(s)
		if got := tell(s); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The highs of compressed and resampled sound end all at once, and the last of them are no tone.
func TestCutoffIsNoTone(t *testing.T) {
	const cut, half = 7200.0 / rate, 400
	taps := make([]float64, 2*half+1)
	for i := range taps {
		n := float64(i - half)
		taps[i] = 2 * cut * (0.42 + 0.5*math.Cos(math.Pi*n/half) + 0.08*math.Cos(2*math.Pi*n/half))
		if n != 0 {
			taps[i] *= math.Sin(2*math.Pi*cut*n) / (2 * math.Pi * cut * n)
		}
	}
	for _, beep := range []bool{false, true} {
		s := newScene(4)
		noise := make([]float64, len(s.left)+len(taps))
		for i := range noise {
			noise[i] = s.random.NormFloat64()
		}
		s.add(0, 4, 0.05, 0, func(at float64) float64 {
			v, from := 0.0, int(math.Round(at*rate))
			for i, w := range taps {
				v += w * noise[from+i]
			}
			return v
		})
		if beep {
			s.add(1, 1, 0.1, 0, sine(7000))
		}
		if tones := s.audio().Tones(); beep != (len(tones) == 1 && math.Abs(tones[0].Low-7000) < 20) || !beep && len(tones) > 0 {
			t.Errorf("with a beep %v: %+v", beep, tones)
		}
	}
}

func TestStretchesAndTexture(t *testing.T) {
	s := newScene(20)
	white := func(float64) float64 { return s.random.NormFloat64() }
	low := 0.0
	rumble := func(float64) float64 { low += 0.03 * (s.random.NormFloat64() - low); return low * 8 }
	before, high := 0.0, 0.0
	hiss := func(float64) float64 { v := s.random.NormFloat64(); high = v - before; before = v; return high }
	s.add(0, 20, 0.001, 0, white)
	s.add(3, 2, 0.1, 0, func(at float64) float64 { return math.Exp(-2*at) * white(at) })
	s.add(8, 3, 0.1, 0, func(at float64) float64 { return rumble(at) * (1 + 0.9*math.Sin(2*math.Pi*8*at)) })
	s.add(15, 2, 0.05, 0, hiss)
	var got []string
	for _, l := range s.audio().Stretches() {
		got = append(got, fmt.Sprintf("%.0f-%.0f %s", l.Start, l.End, s.audio().Texture(l.Start, l.End)))
	}
	if text := strings.Join(got, "; "); text != "3-4 bright noise dying away; 8-11 low rumble throbbing 8/s; 15-17 hiss" {
		t.Error(text)
	}
}

func TestSeveralBells(t *testing.T) {
	// A bell: pitches that are no whole numbers of times the lowest, the higher ones shorter.
	bell := func(hz float64) func(float64) float64 {
		return func(t float64) float64 {
			v := 0.0
			for i, times := range []float64{0.5, 1, 1.19, 1.5, 2, 2.67} {
				v += math.Exp(-t*(0.5+0.3*float64(i))) * math.Sin(2*math.Pi*hz*times*t+float64(i))
			}
			return v / 4 * min(1, t/0.002)
		}
	}
	for want, notes := range map[bool][]float64{false: {520}, true: {520, 655, 440}} {
		s := newScene(24)
		s.add(0, 24, 0.001, 0, func(float64) float64 { return s.random.NormFloat64() })
		for i := range 15 {
			s.add(0.5+1.5*float64(i), 6, 0.2, 0, bell(notes[i%len(notes)]))
		}
		if got := s.audio().Several(0, 24); got != want {
			t.Errorf("%d kinds of bell: several %v", len(notes), got)
		}
	}
}

func TestColour(t *testing.T) {
	for want, f := range map[string]func(float64) float64{
		"dull":  func(t float64) float64 { return math.Exp(-t*30) * sine(90)(t) },
		"sharp": func(t float64) float64 { return math.Exp(-t*200) * sine(5000)(t) },
		"":      knock(900),
	} {
		s := newScene(1)
		s.add(0.5, 0.3, 0.5, 0, f)
		if got := s.audio().Colour(0.5); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestLocalMedian(t *testing.T) {
	rng := rand.New(rand.NewPCG(775, 203))
	for n := 1; n <= 32; n++ {
		v := make([]float64, n)
		for i := range 300 {
			// Silence, clipped peaks and repeated plateaux are common.
			for j := range v {
				v[j] = float64(rng.IntN(1+i%19)) - 12
			}
			want := slices.Clone(v)
			slices.Sort(want)
			if got := middle(v); got != want[n/2] {
				t.Fatalf("median %v for %v", got, want)
			}
		}
	}
}

func TestToneEnergies(t *testing.T) {
	rng := rand.New(rand.NewPCG(399, 9))
	for _, hop := range []int{0, 80, 221} {
		for _, n := range []int{4, 320, 441, 480} {
			x := make([]float32, n+3*hop)
			for i := range x {
				x[i] = rng.Float32() - .5
			}
			var c [4]float64
			hz := [4]float64{697, 770, 852, 941}
			if hop != 0 {
				hz = [4]float64{440, 440, 440, 440}
			}
			for i, h := range hz {
				c[i] = coefficient(h, rate)
			}
			for i, energy := range toneEnergies(x, n, hop, c) {
				var re, im float64
				for j, v := range x[hop*i:][:n] {
					s, q := math.Sincos(2 * math.Pi * hz[i] * float64(j) / rate)
					re += q * float64(v)
					im += s * float64(v)
				}
				if want := 2 * (re*re + im*im) / float64(n); math.Abs(want-energy) > 1e-10 {
					t.Fatalf("hop=%d size=%d filter=%d: %v, want %v", hop, n, i, energy, want)
				}
			}
		}
	}
}

func TestMorse(t *testing.T) {
	send := func(s *scene, at, unit float64, code string) {
		for _, c := range code {
			switch c {
			case '.', '-':
				length := map[rune]float64{'.': 1, '-': 3}[c] * unit
				s.add(at, length, 0.2, 0, ramped(length, sine(700)))
				at += length + unit
			case ' ':
				at += 2 * unit
			}
		}
	}
	for name, c := range map[string]struct {
		code, want string
	}{
		"letters and words":        {"-.-. --.-   -.. .   .-. ..- ... - .-.. .", "CQ DE RUSTLE"},
		"sent as one":              {"...---...", "SOS"},
		"even beeps are no letter": {". . . . . . . . .", ""},
	} {
		s := newScene(14)
		s.add(0, 14, 0.01, 0, func(float64) float64 { return s.random.NormFloat64() })
		send(s, 1, 0.08, c.code)
		got := ""
		for _, m := range s.audio().Morse() {
			got += m.Text
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestKeys(t *testing.T) {
	s := newScene(6)
	s.add(0, 6, 0.005, 0, func(float64) float64 { return s.random.NormFloat64() })
	for i, k := range [][2]float64{{770, 1336}, {770, 1336}, {941, 1336}, {697, 1209}, {852, 1477}, {941, 1477}} {
		s.add(0.5+0.25*float64(i), 0.1, 0.1, 0, ramped(0.1, func(t float64) float64 { return sine(k[0])(t) + sine(k[1])(t) }))
	}
	if got := s.audio().Keys(); len(got) != 1 || got[0].Text != "55019#" || math.Abs(got[0].Start-0.5) > 0.05 {
		t.Errorf("%+v", got)
	}
	music := newScene(20)
	music.add(0, 20, 0.2, 0, chords)
	if got := music.audio().Keys(); len(got) > 0 {
		t.Errorf("music pressed %+v", got)
	}
}

func TestSwoop(t *testing.T) {
	s := newScene(4)
	s.add(0, 4, 0.0005, 0, func(float64) float64 { return s.random.NormFloat64() })
	zap := glide(3000, 400, 0.2)
	s.add(1, 0.2, 0.3, 0, func(t float64) float64 { return zap(t) * math.Exp(-6*t) })
	s.add(2, 0.3, 0.3, 0, knock(800))
	if from, to, ok := s.audio().Swoop(1); !ok || from < 2300 || to > 800 {
		t.Errorf("a zap from 3000 to 400 Hz: %.0f to %.0f, %v", from, to, ok)
	}
	if from, to, ok := s.audio().Swoop(2); ok {
		t.Errorf("a knock runs from %.0f to %.0f", from, to)
	}
}
