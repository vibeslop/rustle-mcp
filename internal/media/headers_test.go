package media

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vibeslop/rustle-mcp/internal/proc"
	"github.com/vibeslop/rustle-mcp/internal/rustle"
)

func TestFrameRateIsThePeakOnlyForVariableRateVideo(t *testing.T) {
	for _, c := range []struct{ average, peak, want float64 }{
		{30, 30, 30},
		{4.4, 60, 60},
		{0.155, 30, 30},
		// Interlaced: r_frame_rate is the field rate.
		{29.97, 59.94, 29.97},
		// A stray one-tick interval.
		{30, 90000, 30},
		{0, 25, 25},
	} {
		if got := FrameRate(c.average, c.peak); got != c.want {
			t.Errorf("FrameRate(%v, %v) = %v, want %v", c.average, c.peak, got, c.want)
		}
	}
}

func TestAVariableRateRecordingProbesAtItsPeakRateEitherWay(t *testing.T) {
	ffmpeg := proc.Which("ffmpeg")
	if ffmpeg == "" {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	for _, name := range []string{"screen.mov", "screen.mp4"} {
		clip := filepath.Join(dir, name)
		// 60 fps while it moves, held still between: about 4 fps on average.
		out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=60:duration=1.6",
			"-vf", `select='lt(t\,0.05)+between(t\,0.4\,0.41)+between(t\,0.8\,0.81)+gte(t\,1.55)'`,
			"-fps_mode", "vfr", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", clip).CombinedOutput()
		if err != nil {
			t.Fatalf("ffmpeg: %v %s", err, out)
		}
		header := ProbeHeader(clip)
		if header == nil || header.FPS != 60 {
			t.Errorf("%s: header probe %+v, want 60 fps", name, header)
		}
		s, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
		if err != nil {
			t.Fatal(err)
		}
		probed, err := ProbeInput(context.Background(), clip, s)
		if err != nil || probed.FPS != 60 {
			t.Errorf("%s: ffprobe %+v %v, want 60 fps", name, probed, err)
		}
	}
	// A constant rate is unchanged.
	if p := ProbeHeader(indexClip(t)); p == nil || p.FPS != 30 {
		t.Errorf("constant rate %+v, want 30 fps", p)
	}
}
