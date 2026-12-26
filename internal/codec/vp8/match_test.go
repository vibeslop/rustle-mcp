package vp8

import (
	"bytes"
	"encoding/binary"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// samples are the frames of an IVF file.
func samples(file []byte) (out [][]byte) {
	if len(file) < 32 {
		return nil
	}
	for file = file[32:]; len(file) >= 12; {
		n := int(binary.LittleEndian.Uint32(file))
		file = file[12:]
		if n < 0 || n > len(file) {
			break
		}
		out, file = append(out, file[:n]), file[n:]
	}
	return out
}

func encode(t testing.TB, ffmpeg, source string, options ...string) (stream []byte) {
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", "yuv420p", "-c:v", "libvpx"}, options...)
	if i := slices.Index(args, "-twice"); i >= 0 {
		// Only with a second pass does the encoder look ahead, for frames that aren't shown
		// which it makes from several.
		args = append(slices.Delete(args, i, i+1), "-passlogfile", filepath.Join(t.TempDir(), "pass"))
		first := exec.Command(ffmpeg, append(slices.Clone(args), "-pass", "1", "-f", "null", "-")...)
		if out, err := first.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", options, err, out)
		}
		args = append(args, "-pass", "2")
	}
	command := exec.Command(ffmpeg, append(args, "-f", "ivf", "-")...)
	var problems bytes.Buffer
	command.Stderr = &problems
	stream, err := command.Output()
	if err != nil {
		t.Fatalf("%v: %v %s", options, err, problems.String())
	}
	return stream
}

// planes are a picture's samples without what is beside them.
func planes(p *codec.Picture) (all []byte) {
	for y := range p.Height {
		all = append(all, p.Y[y*p.StrideY:][:p.Width]...)
	}
	for _, c := range [2][]byte{p.U, p.V} {
		for y := range (p.Height + 1) / 2 {
			all = append(all, c[y*p.StrideC:][:(p.Width+1)/2]...)
		}
	}
	return all
}

// compare decodes a stream here and with ffmpeg, and reports the first difference.
func compare(t *testing.T, ffmpeg, decoder string, stream []byte) {
	t.Helper()
	command := exec.Command(ffmpeg, "-v", "error", "-c:v", decoder, "-f", "ivf", "-i", "-", "-pix_fmt", "yuv420p", "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	command.Stdin = bytes.NewReader(stream)
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	d, _ := New(nil)
	count := 0
	for i, s := range samples(stream) {
		pictures, err := d.Decode(s, int64(i), false)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		for _, p := range pictures {
			got := planes(p)
			if len(want) < len(got) {
				t.Fatalf("ffmpeg made only %d pictures", count)
			}
			if !bytes.Equal(got, want[:len(got)]) {
				for k := range got {
					if got[k] != want[k] {
						plane, across, at := 0, p.Width, k
						if at >= p.Width*p.Height {
							at -= p.Width * p.Height
							plane, across = 1, (p.Width+1)/2
						}
						t.Fatalf("picture %d differs first in plane %d at x %d, y %d: %d, not %d", count, plane, at%across, at/across, got[k], want[k])
					}
				}
			}
			want = want[len(got):]
			count++
			p.Release()
		}
	}
	if count == 0 || len(want) > 0 {
		t.Fatalf("%d pictures, and ffmpeg made %d bytes more", count, len(want))
	}
}

func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	test := "testsrc2=s=322x182:r=30:d=1"
	zoom := "mandelbrot=s=352x288:r=30:end_scale=0.1:end_pts=60,trim=duration=1.5"
	noise := "testsrc2=s=176x144:r=30:d=1,noise=alls=60:allf=t"
	pan := "testsrc2=s=640x360:r=30:d=2,rotate=t:ow=320:oh=180"
	for _, c := range []struct{ name, source, options string }{
		{"plain", test, "-b:v 300k"},
		{"good", test, "-b:v 1M"},
		{"poor", test, "-b:v 40k -qmin 40 -qmax 63"},
		{"fine", noise, "-qmin 0 -qmax 1 -crf 0 -b:v 20M"},
		{"noise", noise, "-b:v 300k"},
		{"stills", test, "-g 1 -b:v 2M"},
		{"zoom", zoom, "-b:v 500k"},
		{"turning", pan, "-b:v 500k"},
		{"hidden", pan, "-twice -b:v 300k -auto-alt-ref 1 -lag-in-frames 16"},
		{"several", zoom, "-twice -b:v 200k -auto-alt-ref 1 -lag-in-frames 25 -arnr-maxframes 7 -arnr-strength 5"},
		{"best", pan, "-deadline best -b:v 500k"},
		{"quick", pan, "-deadline realtime -cpu-used 8 -b:v 500k"},
		{"partitions", test, "-slices 8 -b:v 500k"},
		{"two partitions", test, "-slices 2 -b:v 500k"},
		{"profile 1", pan, "-profile:v 1 -b:v 300k"},
		{"profile 2", pan, "-profile:v 2 -b:v 300k"},
		{"profile 3", pan, "-profile:v 3 -b:v 300k"},
		{"resilient", pan, "-error-resilient default -b:v 300k"},
		{"resilient parts", pan, "-error-resilient partitions -slices 4 -b:v 300k"},
		{"screen", test, "-screen-content-mode 1 -b:v 300k -deadline realtime"},
		{"sharp", pan, "-sharpness 5 -b:v 200k"},
		{"sharper", pan, "-sharpness 2 -b:v 200k"},
		{"tiny", "testsrc2=s=16x16:r=30:d=0.5", "-b:v 50k"},
		{"narrow", "testsrc2=s=18x130:r=30:d=0.5", "-b:v 50k"},
		{"odd", "testsrc2=s=161x91:r=30:d=0.5", "-b:v 100k"},
		{"keyframes", pan, "-g 7 -b:v 300k"},
		{"background", "testsrc2=s=320x180:r=10:d=2,fps=30", "-static-thresh 500 -deadline realtime -cpu-used 5 -b:v 200k"},
		{"large", "testsrc2=s=1920x1080:r=30:d=0.2", "-b:v 5M -deadline realtime -cpu-used 5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stream := encode(t, ffmpeg, c.source, strings.Fields(c.options)...)
			compare(t, ffmpeg, "vp8", stream)
			compare(t, ffmpeg, "libvpx", stream)
		})
	}
}
