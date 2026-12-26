package hearing

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

func TestScoresMatchTraining(t *testing.T) {
	var want struct {
		Columns []int
		Scores  [][]float64
	}
	file, err := os.ReadFile("testdata/master.json")
	if err == nil {
		err = json.Unmarshal(file, &want)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(want.Columns) != 3 || len(want.Scores) != len(want.Columns) {
		t.Fatal("missing reference scores")
	}
	pcm := make([]float32, passColumns*patch*hop)
	for i := range pcm {
		at := float64(i) / Rate
		pcm[i] = float32(0.3*math.Sin(2*math.Pi*(180+90*at)*at)*(1+math.Sin(2*math.Pi*4*at)) + 0.05*math.Sin(math.Mod(2*math.Pi*2500*at*at, 2*math.Pi)))
	}
	got := loaded().scores(frontEnd().spectrogram(pcm, 0, passColumns*patch), passColumns, newWorkspace())
	worst, sum := 0.0, 0.0
	for i, c := range want.Columns {
		if len(want.Scores[i]) != answers {
			t.Fatalf("missing answers at column %d", c)
		}
		for k, v := range want.Scores[i] {
			d := math.Abs(v - float64(got[c*answers+k]))
			worst = max(worst, d)
			sum += d
		}
	}
	t.Logf("worst %.5f, mean %.6f", worst, sum/float64(answers*3))
	if worst > 0.01 {
		t.Error("the scores differ")
	}
}
