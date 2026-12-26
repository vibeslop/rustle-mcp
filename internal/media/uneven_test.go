package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// Frames moved to a sound are unevenly apart; each must still be the one on screen then, in
// files with and without an index.
func TestSampleAtUnevenTimes(t *testing.T) {
	s, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	want := []float64{0, 1, 2.5, 3, 3.6, 5, 6, 7.4, 8, 9, 10.2, 11}
	for _, name := range []string{"a.mp4", "a.ts", "a.mkv"} {
		path := filepath.Join(t.TempDir(), name)
		if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=10:d=12", "-c:v", "libx264", "-g", "50", path).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		info, err := Describe(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Width != 160 || info.Height != 90 || math.Abs(info.FPS-10) > 0.2 || math.Abs(info.Duration-12) > 0.11 {
			t.Errorf("%s: %+v", name, info)
		}
		src := &Input{Input: path, Native: [2]int{160, 90}, FPS: info.FPS}
		got, err := Sample(context.Background(), src, want, [2]int{160, 90}, &SampleOptions{Settings: s, Spacing: 1, Ceiling: 12})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d frames, want %d", name, len(got), len(want))
		}
		for i, f := range got {
			if math.Abs(f.At-want[i]) > 0.0051 {
				t.Errorf("%s: frame %d at %.3f, want %.3f", name, i+1, f.At, want[i])
			}
		}
	}
}

func TestFrameRateIsThePeakOnlyForVariableRateVideo(t *testing.T) {
	for _, c := range []struct{ average, peak, want float64 }{
		{30, 30, 30},
		{4.4, 60, 60},
		{0.155, 30, 30},
		// A stray one-tick interval.
		{30, 90000, 30},
		{0, 25, 25},
	} {
		if got := FrameRate(c.average, c.peak); got != c.want {
			t.Errorf("FrameRate(%v, %v) = %v, want %v", c.average, c.peak, got, c.want)
		}
	}
}
