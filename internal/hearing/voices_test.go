package hearing

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
)

// People who take turns are told apart, and keep their numbers from one part of a recording
// to the next.
func TestVoicesAreSorted(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	person := func() (v Voice) {
		for i := range v {
			v[i] = float32(random.NormFloat64())
		}
		v.unit()
		return v
	}
	people := []Voice{person(), person(), person()}
	// said is who talks, with how long, in stretches as noisy as real ones.
	said := func(turns ...[2]float64) (heard Speakers) {
		at := 0.0
		for _, turn := range turns {
			for range int(turn[1] / voiceHop) {
				v := people[int(turn[0])]
				for i := range v {
					v[i] += float32(random.NormFloat64()) * 0.09
				}
				v.unit()
				heard = append(heard, stretch{at, at + voiceHop, v})
				at += voiceHop
			}
		}
		return heard
	}
	who := func(turns []Turn) (out []int) {
		for _, turn := range turns {
			out = append(out, turn.Voice)
		}
		return out
	}
	turns, known := said([2]float64{0, 8}, [2]float64{1, 4}, [2]float64{0, 4}, [2]float64{1, 12}).Sort(nil)
	if got := who(turns); !slices.Equal(got, []int{0, 1, 0, 1}) || len(known) != 2 {
		t.Errorf("turns %v of %d voices", turns, len(known))
	}
	if at := turns[1].At; at < 7.5 || at > 8.5 {
		t.Errorf("the second voice begins at %v, not 8", at)
	}
	turns, known = said([2]float64{2, 6}, [2]float64{1, 6}, [2]float64{2, 4}, [2]float64{0, 6}).Sort(known)
	if got := who(turns); !slices.Equal(got, []int{2, 1, 2, 0}) || len(known) != 3 {
		t.Errorf("then turns %v of %d voices", turns, len(known))
	}
	// One moment that sounds different is nobody new.
	turns, known = said([2]float64{0, 8}, [2]float64{1, 0.8}, [2]float64{0, 8}).Sort(nil)
	if len(turns) != 1 || len(known) != 1 {
		t.Errorf("one voice with a cough: turns %v of %d voices", turns, len(known))
	}
}

// The head must make of the reference sound what the one it was packed from makes, but for
// what 4 bits change in the layers below it.
func TestVoicesMatchReference(t *testing.T) {
	var want struct {
		Steps int
		Voice Voice
	}
	raw, err := os.ReadFile("testdata/voices.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	r := lettersLoaded().listen([][]float32{chirp()}, 0, 2)
	for i := range voiceLayers {
		r.layer(i)
	}
	n, p, s := voiceNet(), &r.pieces[0], &letterSpace{}
	if p.steps != want.Steps {
		t.Fatalf("%d steps, want %d", p.steps, want.Steps)
	}
	got := n.pool(n.frames(p, s), 0, p.steps, s)
	if alike := got.alike(&want.Voice); alike < 0.99 {
		t.Errorf("the voice is %.3f like the reference", alike)
	} else {
		t.Logf("%.5f like the reference", alike)
	}
}
