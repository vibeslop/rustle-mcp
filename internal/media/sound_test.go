package media

import (
	"slices"
	"testing"
)

func TestVerifiedSilenceAndMissingPackets(t *testing.T) {
	// Both runs contain silence. The holes between and around them look
	// identical after resampling unless the decoder preserves their locations.
	zero := [][]float32{make([]float32, 800)}
	x := sound{rate: 8000, runs: []run{{.1, zero}, {.5, zero}}}
	pcm := x.resample(.05, .70, 16000, 1)
	if !slices.Equal(pcm.Gaps, [][2]int{{0, 800}, {2400, 7200}, {8800, 10400}}) {
		t.Fatalf("gaps: %v", pcm.Gaps)
	}
	if !slices.Equal(pcm.Channels[0], make([]float32, 10400)) {
		t.Fatal("gap metadata changed the samples")
	}
	if p := x.resample(.12, .18, 16000, 1); len(p.Gaps) != 0 {
		t.Fatal("silence is valid audio")
	}
}
