package hearing

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestPassCoverage(t *testing.T) {
	for _, n := range []int{1, 2, 61, 62, 63, 64, 78, 109, 110, 111, 113, 250, 750, 3750} {
		for offset := range passEvery {
			v := master.windows(n, int64(offset*(patch*hop)))
			if n <= maxPatches && len(v) != 1 || n == 750 && offset == 0 && len(v) != 16 {
				t.Fatalf("%d columns got %d passes", n, len(v))
			}
			next := 0
			for i, p := range v {
				if p.width > maxPatches || p.width < passColumns || p.first > next || i > 0 && (p.first <= v[i-1].first || next-p.first < passColumns-passEvery) {
					t.Fatalf("%d columns at %d: %+v", n, offset, v)
				}
				next = p.first + p.width
			}
			if next != max(n, passColumns) {
				t.Fatalf("%d columns end at %d", n, next)
			}
		}
	}
}

func TestIdenticalPassesOnly(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(417, 91))
	pcm := make([]float32, 26*Rate)
	for i := range pcm {
		pcm[i] = 0.1 * (rng.Float32() - 0.5)
	}
	// A genuinely overlapping request starts and ends inside the first one.
	for _, score := range []func(context.Context, []float32, int64, *PassCache, int) (*Analysis, error){Analyze, Timing} {
		var cache PassCache
		a, err := score(ctx, pcm, 0, &cache, 1)
		if err != nil {
			t.Fatal(err)
		}
		const begin = 43 * StepSamples // A seek between Soundmaster columns.
		audio := slices.Clone(pcm[begin : len(pcm)-2000])
		check := func(reused bool) {
			t.Helper()
			b, err := score(ctx, audio, begin, &cache, 2)
			if err != nil {
				t.Fatal(err)
			}
			// This row is in a single interior window for both views.
			const at = 80 * patch * hop
			span := a.model.frames * hop
			if got := &a.Steps[at/span][0] == &b.Steps[(at-int(b.start))/span][0]; got != reused {
				t.Fatalf("reuse at common pass: %v, want %v", got, reused)
			}
			fresh, err := score(ctx, audio, begin, nil, 1)
			if err != nil || len(b.Steps) != len(fresh.Steps) {
				t.Fatalf("steps %v", err)
			}
			for i, row := range b.Steps {
				if len(row) != b.model.answers || !slices.Equal(row, fresh.Steps[i]) {
					t.Fatalf("reuse changed scores at %d", i)
				}
			}
		}
		check(true)
		audio[9*Rate] += 0.6
		check(false)
	}
}

func TestSinglePassAndSilence(t *testing.T) {
	pcm := tone(415, 10, 0.2)
	clear(pcm[3*Rate : 4*Rate])
	a, err := Analyze(context.Background(), pcm, 0, nil, 1)
	got := a.Steps
	if err != nil || len(got) != 63 {
		t.Fatalf("%d rows: %v", len(got), err)
	}
	want := loaded().scores(frontEnd().spectrogram(pcm, 0, maxPatches*patch), maxPatches, newWorkspace())
	for i, row := range got {
		if i*(patch*hop) >= 3*Rate && (i+1)*(patch*hop) <= 4*Rate {
			if slices.Max(row) != 0 {
				t.Fatal("silence is labelled")
			}
		} else if !slices.Equal(row, want[i*answers:][:answers]) {
			t.Fatalf("ten-second clip differs at %d", i)
		}
	}
}

func TestPassCacheEvictsTheOldestWindow(t *testing.T) {
	var c PassCache
	rows := make([][]float32, passColumns)
	key := func(at int64) passKey { return passKey{detector: &master, at: at} }
	count := int64(cachedBytes / scored{key(0), rows}.bytes())
	for i := range count {
		c.put(key(i), rows)
	}
	if c.get(key(0)) == nil {
		t.Fatal("discarded a recent score")
	}
	c.put(key(count), rows)
	if c.get(key(0)) == nil || c.get(key(1)) != nil || c.size > cachedBytes {
		t.Fatalf("incorrect eviction at %d bytes", c.size)
	}
	if c.get(passKey{detector: &timing}) != nil {
		t.Fatal("crossed detector clocks")
	}
}

func TestSoundTable(t *testing.T) {
	coarse, fine := strings.Split(strings.TrimSpace(labelFile), "\n"), strings.Split(strings.TrimSpace(fineLabelFile), "\n")
	extras := 0
	for line := range strings.Lines(nameList) {
		if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
			extras++
		}
	}
	if len(coarse) != labelCount || len(fine) != fineLabels || extras != nameCount {
		t.Fatalf("labels: %d, %d, %d", len(coarse), len(fine), extras)
	}
	owner := map[int]string{}
	seen := map[string]bool{}
	for _, s := range soundTable() {
		if s.name == "" || seen[s.name] || s.any.guess == 0 {
			t.Errorf("invalid kind %q", s.name)
		}
		seen[s.name] = true
		if len(s.fine) == 0 {
			t.Errorf("%s has no label for timing", s.name)
		}
		for _, id := range s.fine {
			if id < 0 || id >= fineLabels {
				t.Errorf("%s: invalid timing index %d", s.name, id)
			}
		}
		for _, m := range s.members {
			if prior, ok := owner[m.answer]; ok {
				t.Errorf("label %d shared between %s and %s", m.answer, prior, s.name)
			}
			owner[m.answer] = s.name
			if m.answer < 0 || m.answer >= answers || m.finer <= 0 {
				t.Errorf("invalid %s member %+v", s.name, m)
			}
		}
		for _, v := range s.vaguer {
			if v < 0 || v >= len(soundTable()) {
				t.Fatalf("unknown kind %d", v)
			}
		}
	}
	for line := range strings.Lines(soundFile) {
		_, vaguer, _ := strings.Cut(strings.TrimSpace(line), "|")
		if line[0] == '#' || vaguer == "" {
			continue
		}
		for _, name := range strings.Split(vaguer, ",") {
			if !seen[strings.TrimSpace(name)] {
				t.Errorf("%q names no sound in %s", name, line)
			}
		}
	}
	if len(voices()) == 0 {
		t.Fatal("no speech labels")
	}
}

// Exercise the duration and overlap rules independently of the trained weights.
func TestEvents(t *testing.T) {
	v := soundTable()
	col := func(name string) int {
		i := slices.IndexFunc(v, func(s sound) bool { return s.name == name })
		if i < 0 {
			t.Fatal(name)
		}
		return i
	}
	const n = 500
	level := make([]float64, n*patch)
	steps := make([][]float32, n)
	for i := range steps {
		steps[i] = make([]float32, answers)
	}
	tracks := make([][]float32, len(v))
	for k := range tracks {
		tracks[k] = make([]float32, n)
	}
	set := func(name string, first, last int, score float32) {
		first, last = 4*first, 4*last
		row := tracks[col(name)]
		for t := first; t < last; t++ {
			row[t] = score
		}
	}
	set("rain", 0, n/4, 2.1)
	set("animal", 24, 45, 2)
	set("dog", 25, 30, 2.2)
	set("dog", 36, 45, 2.1)
	set("dog", 70, 73, 1.3)
	set("speech", 30, 90, 2)
	set("door", 94, 123, 0.8)
	for _, m := range v[col("dog")].members {
		if m.name == "dog barking" && m.finer < 1 {
			steps[26][m.answer] = 1
		}
	}
	got := detected(v, tracks, tracks, &Analysis{Steps: steps}, level, true)
	slices.SortFunc(got, func(a, b Event) int { return int(math.Round((a.Start - b.Start) / StepSeconds)) })
	if len(got) != 3 || got[0].Sound != "rain" || got[1].Sound != "dog barking" || got[2].Sound != "dog" || got[2].Likely || !got[1].Likely {
		t.Fatalf("overlapping events: %+v", got)
	}
	near(t, "bark", got[1].Start, 4, 0.001)
	near(t, "bark end", got[1].End, 7.2, 0.001)
	if !joined(level, 40, 80, 132) {
		t.Fatal("masked gap split an alarm")
	}
	for i := 20 * patch; i < 33*patch; i++ {
		level[i] = -40
	}
	if joined(level, 40, 80, 132) {
		t.Fatal("quiet pause joined two alarms")
	}
}

func TestNames(t *testing.T) {
	checked := map[string]bool{}
	steps := [][]float32{make([]float32, answers)}
	for _, s := range soundTable() {
		if s.name != "door" && s.name != "music" {
			continue
		}
		for _, m := range s.members {
			if m.name != "door creaking" && m.name != "piano" || m.finer >= 1 {
				continue
			}
			clear(steps[0])
			checked[m.name] = true
			steps[0][m.answer] = m.finer / 2
			if name, details := s.called(steps); name != s.name || len(details) > 0 {
				t.Fatalf("faint cue: %s %v", name, details)
			}
			steps[0][m.answer] = 1
			name, details := s.called(steps)
			if s.name == "door" && name != "door creaking" || s.name == "music" && !slices.Contains(details, "piano") {
				t.Fatalf("strong cue: %s %v", name, details)
			}
		}
	}
	if !checked["door creaking"] || !checked["piano"] {
		t.Fatalf("missing names %v", checked)
	}
	events := single([]Event{{Sound: "bell", Start: 1, End: 3}, {Sound: "bell", Start: 2, End: 4, Likely: true}, {Sound: "bell", Start: 6, End: 8}})
	if len(events) != 2 || events[0].End != 4 || !events[0].Likely {
		t.Fatalf("duplicate guesses: %v", events)
	}
}

func BenchmarkTenSeconds(b *testing.B) {
	pcm := tone(320, 10, 0.2)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = Steps(context.Background(), pcm, 1)
	}
}
