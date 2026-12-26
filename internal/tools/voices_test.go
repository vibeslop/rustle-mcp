package tools

import (
	"slices"
	"testing"
)

// A change of voice comes right before the words said with it, though it is heard a little
// early or late.
func TestVoicesComeBeforeTheirWords(t *testing.T) {
	said := &spoken{lines: []string{"0:01 so tell me", "0:04 well it began", "0:09 and then"}, at: []float64{1, 4, 9}}
	turns := []sound{{At: 0.8, Line: "[voice A]", Turn: true}, {At: 4.6, Line: "[voice B]", Turn: true}, {At: 6, Line: "[laughter 0:06-0:08]"}}
	got := besideWords(said, turns, 20, 0)
	want := []string{"[voice A]", "0:01 so tell me", "[voice B]", "0:04 well it began", "[laughter 0:06-0:08]", "0:09 and then"}
	if !slices.Equal(got.lines, want) {
		t.Errorf("got %q", got.lines)
	}
	for i, name := range map[int]string{0: "A", 25: "Z", 26: "AA", 53: "BB"} {
		if voiceName(i) != name {
			t.Errorf("voice %d is %s, not %s", i, voiceName(i), name)
		}
	}
}
