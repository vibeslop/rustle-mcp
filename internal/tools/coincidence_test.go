package tools

import (
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/media"
)

func TestPictureAssociationNeedsPixelsAndControls(t *testing.T) {
	// All variants have precisely the same frame times. Moving a frame
	// towards a sound is never enough to show they are related.
	frames := func(toggle func(i int) bool, global bool) []*media.Frame {
		var all []*media.Frame
		lit := false
		for i := range 17 {
			pix := make([]byte, 54*36*3)
			if toggle(i) {
				lit = !lit
			}
			if lit {
				for j := range pix {
					if global || j/3/54 < 12 && j/3%54 < 18 {
						pix[j] = 200
					}
				}
			}
			all = append(all, media.NewFrame(float64(i)*.25, 54, 36, pix))
		}
		return all
	}
	groups := []acoustics.Match{{Hits: []acoustics.Onset{{At: 470}, {At: 1470}, {At: 2470}, {At: 3470}}}}
	on := func(i int) bool { return i%4 == 2 }
	yes := changes(frames(on, false))
	got := coincidence(groups, yes, .04, false)
	if len(got) != 1 || !strings.Contains(got[0].Line, "upper left") || !strings.Contains(got[0].Line, "#3, #7, #11, #15") {
		t.Fatalf("expected the changing corner: %v", got)
	}
	if got := coincidence(groups, yes, .04, true); len(got) != 1 || !strings.Contains(got[0].Line, "of crop") {
		t.Fatalf("crop: %v", got)
	}
	// A stray change in another corner must not inherit the
	// timestamp of the repeated action.
	yes[1].region = 8
	if got := coincidence(groups, yes, .04, false); len(got) != 1 || got[0].At != 1.47 || !strings.Contains(got[0].Line, "#7, #11, #15") {
		t.Fatalf("first matching change: %v", got)
	}
	for name, pictures := range map[string][]*media.Frame{
		"static":     frames(func(int) bool { return false }, false),
		"shifted":    frames(func(i int) bool { return i%4 == 0 }, false),
		"cuts":       frames(on, true),
		"continuous": frames(func(int) bool { return true }, false),
		"once":       frames(func(i int) bool { return i == 2 }, false),
	} {
		if result := coincidence(groups, changes(pictures), .04, false); len(result) > 0 {
			t.Errorf("%s: %v", name, result)
		}
	}
}
