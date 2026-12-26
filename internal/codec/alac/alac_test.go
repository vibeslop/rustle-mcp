package alac

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
)

const noise = "sine=frequency=440:sample_rate=44100:duration=3,aeval=0.4*val(0)+0.2*sin(t*t*2000)|0.3*val(0)-0.1*random(1)"

// TestMatch compares with the sound that was encoded: Apple Lossless loses nothing.
func TestMatch(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	for _, c := range []struct{ name, args string }{
		{"stereo", "-sample_fmt s16p"}, {"24 bits", "-sample_fmt s32p"}, {"mono", "-ac 1 -sample_fmt s16p"},
		{"fast", "-compression_level 0"}, {"plain", "-compression_level 1"}, {"six channels", "-ac 6"}, {"quiet", "-af volume=0.0002,apad=pad_dur=1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			file, raw := filepath.Join(dir, "a.m4a"), filepath.Join(dir, "a.wav")
			if out, err := exec.Command(ffmpeg, append(append([]string{"-v", "error", "-f", "lavfi", "-i", noise}, strings.Fields(c.args)...), "-c:a", "alac", file)...).CombinedOutput(); err != nil {
				t.Skipf("%s", out)
			}
			if out, err := exec.Command(ffmpeg, "-v", "error", "-i", file, "-c:a", "pcm_f32le", raw).CombinedOutput(); err != nil {
				t.Fatalf("%s", out)
			}
			want, err := exec.Command(ffmpeg, "-v", "error", "-i", file, "-f", "f32le", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			disk, _ := container.NewDisk(file)
			f, err := container.Open(ctx, disk)
			if err != nil {
				t.Fatal(err)
			}
			track := f.Tracks[0]
			d, err := New(track.Config)
			if err != nil {
				t.Fatal(err)
			}
			samples, _ := f.Span(ctx, track, 0, 100)
			data, _ := f.Load(ctx, track, samples)
			at := 0
			for _, p := range data {
				out, err := d.Decode(p)
				if err != nil {
					t.Fatal(err)
				}
				if len(out) == 6 { // Apple puts the middle speaker first and the bass last.
					out = [][]float32{out[1], out[2], out[0], out[5], out[3], out[4]}
				}
				for i := range out[0] {
					for _, channel := range out {
						bits := uint32(want[at]) | uint32(want[at+1])<<8 | uint32(want[at+2])<<16 | uint32(want[at+3])<<24
						if w := math.Float32frombits(bits); math.Abs(float64(w-channel[i])) > 1e-6 {
							t.Fatalf("sample %d is %v, want %v", at/4, channel[i], w)
						}
						at += 4
					}
				}
			}
			if at != len(want) {
				t.Fatalf("%d bytes of sound, want %d", at, len(want))
			}
		})
	}
}

func FuzzDecode(f *testing.F) {
	config := []byte{0, 0, 16, 0, 0, 16, 40, 10, 14, 2, 0, 255, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xac, 0x44}
	f.Add([]byte{0x20, 0, 0, 0, 0x04, 0x01, 0x20, 0x40, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xff, 0xe0})
	codec.Loud = true
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := New(config)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = d.Decode(data)
	})
}
