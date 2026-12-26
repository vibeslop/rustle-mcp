package hearing

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// chirp is the sound scripts/hearing/pack_ears.py makes its reference from.
func chirp() []float32 {
	pcm := make([]float32, 24000)
	for i := range pcm {
		t := float64(i) / Rate
		pcm[i] = float32(0.3*math.Sin(2*math.Pi*(180+90*t)*t)*(1+math.Sin(2*math.Pi*4*t)) + 0.05*math.Sin(2*math.Pi*2500*t*t))
	}
	return pcm
}

// The network must score what the one it was packed from scores.
func TestLettersMatchReference(t *testing.T) {
	var want struct {
		Mel, Scores  []float64
		Every, Steps int
	}
	raw, err := os.ReadFile("testdata/letters.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	mel := letterMel(chirp(), 0)
	// The reference is before levelling: compare the differences between bands.
	for i, v := range want.Mel {
		row, band := i/lettersBands*want.Every, i%lettersBands
		first := want.Mel[i-band]
		got := float64(mel[row*lettersBands+band]-mel[row*lettersBands]) * 4
		if math.Abs(float64(mel[row*lettersBands+band])) < 4 && math.Abs(float64(mel[row*lettersBands])) < 4 && math.Abs(got-(v-first)) > 0.02 {
			t.Fatalf("frame %d band %d: %.4f, want %.4f", row, band, got, v-first)
		}
	}
	for _, workers := range []int{1, 3} {
		scores := lettersLoaded().scores([][]float32{chirp(), chirp(), chirp()}, 0, workers)
		for _, got := range scores {
			if len(got) != want.Steps*len(alphabet) {
				t.Fatalf("%d steps, want %d", len(got)/len(alphabet), want.Steps)
			}
			worst := 0.0
			for i, v := range want.Scores {
				at := i/len(alphabet)*6*len(alphabet) + i%len(alphabet)
				worst = max(worst, math.Abs(float64(got[at])-v))
			}
			if worst > 0.05 {
				t.Fatalf("a score is off by %.3f", worst)
			}
		}
	}
}

func BenchmarkLetters(b *testing.B) {
	pcm := make([]float32, 0, 120*Rate)
	for len(pcm) < 12*Rate {
		pcm = append(pcm, chirp()...)
	}
	lettersLoaded()
	for _, c := range []struct {
		name    string
		workers int
	}{{"1", 1}, {"4", 4}, {"8", 8}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				audio := make([][]float32, 10)
				for i := range audio {
					audio[i] = pcm[:12*Rate]
				}
				lettersLoaded().scores(audio, heldRows, c.workers)
			}
			b.ReportMetric(120/(b.Elapsed().Seconds()/float64(b.N)), "x-real-time")
		})
	}
}
