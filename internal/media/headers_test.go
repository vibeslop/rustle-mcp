package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/proc"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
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

func TestAFragmentedMP4ReadsAsFFprobeReadsIt(t *testing.T) {
	ffmpeg := proc.Which("ffmpeg")
	if ffmpeg == "" {
		t.Skip("needs ffmpeg")
	}
	s, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, args := range map[string][]string{
		// B-frames give the first sample a composition offset, and an edit list takes it back.
		"b-frames.mp4": {"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=4", "-c:v", "libx264", "-bf", "2", "-g", "30", "-pix_fmt", "yuv420p"},
		"no-edits.mp4": {"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=4", "-c:v", "libx264", "-bf", "2", "-g", "25", "-pix_fmt", "yuv420p", "-use_editlist", "0"},
		"sound.mp4":    {"-f", "lavfi", "-i", "sine=duration=4", "-c:a", "aac"},
	} {
		whole := filepath.Join(dir, name)
		args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof", whole)
		if out, err := exec.Command(ffmpeg, append([]string{"-v", "error"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v %s", err, out)
		}
		// A window starts mid-stream: the init segment, then later fragments.
		window := filepath.Join(dir, "window-"+name)
		if out, err := exec.Command(ffmpeg, "-v", "error", "-ss", "2", "-i", whole, "-c", "copy", "-copyts",
			"-movflags", "frag_keyframe+empty_moov+default_base_moof", window).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v %s", err, out)
		}
		for _, path := range []string{whole, window} {
			ours := FragmentProbe(path)
			theirs, err := ProbeInput(context.Background(), path, s)
			if err != nil {
				t.Fatal(err)
			}
			if ours == nil || math.Abs(ours.Start-theirs.Start) > 5e-7 || ours.Width != theirs.Width || ours.Height != theirs.Height {
				t.Errorf("%s: %+v, ffprobe %+v", filepath.Base(path), ours, theirs)
			}
		}
	}
	if FragmentProbe(indexClip(t)) != nil {
		t.Error("a file that isn't fragmented read as one")
	}
}

func TestAWindowsOverviewTakesTheKeyframesASeekWouldFind(t *testing.T) {
	ffmpeg := proc.Which("ffmpeg")
	if ffmpeg == "" {
		t.Skip("needs ffmpeg")
	}
	// 12 s at 25 fps with a keyframe every 2 s, fragmented as a YouTube window is.
	window := filepath.Join(t.TempDir(), "window.mp4")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=12",
		"-c:v", "libx264", "-g", "50", "-keyint_min", "50", "-bf", "2", "-pix_fmt", "yuv420p",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof", window).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	s, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	probe := FragmentProbe(window)
	times := []float64{0.3, 2.9, 5.5, 8.1, 10.7}
	run := func(isWindow bool) []float64 {
		source := &Input{Input: window, Start: probe.Start, Native: [2]int{320, 180}, FPS: 25, Duration: 12, Window: isWindow}
		frames, err := Sample(context.Background(), source, times, [2]int{160, 90}, &SampleOptions{Settings: s, Spacing: 2.6, Overview: true, Ceiling: 12})
		if err != nil {
			t.Fatal(err)
		}
		var at []float64
		for _, f := range frames {
			at = append(at, f.At)
		}
		return at
	}
	// Each time takes the keyframe at or before it within half the spacing, else the next.
	want := []float64{0, 2, 6, 8, 10}
	if got := run(true); !slices.Equal(got, want) {
		t.Errorf("window pass %v, want %v", got, want)
	}
	if got := run(false); !slices.Equal(got, want) {
		t.Errorf("seeking %v, want %v", got, want)
	}
}
