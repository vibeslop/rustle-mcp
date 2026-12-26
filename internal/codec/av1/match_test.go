package av1

import (
	"bytes"
	"encoding/binary"
	"os/exec"
	"strconv"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

func init() { codec.Loud = true }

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

// each decodes a stream and calls show with its pictures' planes, at their own depth: a byte
// a sample for 8 bits, else two.
func each(t testing.TB, stream []byte, threads int, show func(sample int, l *frame, all []byte)) {
	d := &decoder{threads: threads}
	i := 0
	d.shown = func(f *frame) {
		from := &f.raster
		if f.grain.on {
			grained := d.rasters.get(f.upscaled, f.height, &f.layout)
			f.roughen(&grained)
			from = &grained
		}
		var all []byte
		for plane := range f.count {
			subX, subY := f.sub(plane)
			w, h := (f.upscaled+subX)>>subX, (f.height+subY)>>subY
			for j := range h {
				for _, v := range from.planes[plane][j*from.strides[plane]:][:w] {
					all = append(all, byte(v))
					if f.depth > 8 {
						all = append(all, byte(v>>8))
					}
				}
			}
		}
		show(i, f, all)
	}
	for _, s := range samples(stream) {
		if _, err := d.Decode(s, int64(i), false); err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		i++
	}
	d.Flush()
}

func encode(t testing.TB, ffmpeg, source, format string, options ...string) (stream []byte) {
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", format, "-c:v", "libsvtav1"}, options...)
	command := exec.Command(ffmpeg, append(args, "-f", "ivf", "-")...)
	var problems bytes.Buffer
	command.Stderr = &problems
	stream, err := command.Output()
	if err != nil {
		t.Fatalf("%v: %v %s", options, err, problems.String())
	}
	return stream
}

// compare decodes a stream here and with ffmpeg, and reports the first difference.
func compare(t *testing.T, ffmpeg string, stream []byte) {
	t.Helper()
	command := exec.Command(ffmpeg, "-v", "error", "-c:v", "libdav1d", "-f", "ivf", "-i", "-", "-fps_mode", "passthrough", "-noautoscale", "-f", "rawvideo", "-")
	command.Stdin = bytes.NewReader(stream)
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, threads := range []int{1, 6} {
		t.Run(strconv.Itoa(threads), func(t *testing.T) { match(t, stream, want, threads) })
	}
}

func match(t *testing.T, stream, want []byte, threads int) {
	count := 0
	each(t, stream, threads, func(sample int, f *frame, got []byte) {
		if count++; len(got) > len(want) {
			t.Fatalf("picture %d of %d bytes, ffmpeg has %d left", count, len(got), len(want))
		}
		w := want[:len(got)]
		if want = want[len(got):]; bytes.Equal(got, w) {
			return
		}
		differ, first := 0, -1
		for k := range got {
			if got[k] != w[k] {
				if differ++; first < 0 {
					first = k
				}
			}
		}
		at, plane, across := first, 0, f.upscaled
		if f.depth > 8 {
			at /= 2
		}
		if at >= f.upscaled*f.height {
			at -= f.upscaled * f.height
			across, plane = (f.upscaled+f.subX)>>f.subX, 1
			if n := across * ((f.height + f.subY) >> f.subY); at >= n {
				at, plane = at-n, 2
			}
		}
		t.Fatalf("picture %d (sample %d) differs first in plane %d at x %d, y %d: %d, not %d; %d bytes differ", count, sample, plane, at%across, at/across, got[first], w[first], differ)
	})
	if len(want) > 0 || count == 0 {
		t.Fatalf("%d pictures, ffmpeg made %d bytes more", count, len(want))
	}
}

func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	const test, noise, cells = "testsrc2=s=322x182:r=30:d=1", "mandelbrot=s=320x192:r=25:end_scale=0.1,trim=duration=1", "life=s=256x144:r=10:mold=10:life_color=#C83232:death_color=#3232C8,trim=duration=2"
	for _, c := range []struct {
		name, source, format string
		options              []string
	}{
		{"key only, no filters", test, "yuv420p", []string{"-g", "1", "-svtav1-params", "enable-dlf=0:enable-cdef=0:enable-restoration=0:scm=0"}},
		{"key only", test, "yuv420p", []string{"-g", "1"}},
		{"plain", test, "yuv420p", nil},
		{"slow", test, "yuv420p", []string{"-preset", "2"}},
		{"fast", test, "yuv420p", []string{"-preset", "12"}},
		{"mandelbrot", noise, "yuv420p", []string{"-preset", "4"}},
		{"ten bits", noise, "yuv420p10le", []string{"-preset", "4"}},
		{"screen", cells, "yuv420p", []string{"-preset", "4", "-svtav1-params", "scm=1"}},
		{"tiles", "testsrc2=s=640x360:r=30:d=1", "yuv420p", []string{"-svtav1-params", "tile-columns=2:tile-rows=1"}},
		{"narrower", noise, "yuv420p", []string{"-svtav1-params", "superres-mode=1:superres-denom=13:superres-kf-denom=11"}},
		{"grain", noise, "yuv420p", []string{"-svtav1-params", "film-grain=20"}},
		{"deep grain", noise, "yuv420p10le", []string{"-svtav1-params", "film-grain=20"}},
		{"low delay", test, "yuv420p", []string{"-svtav1-params", "pred-struct=1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			compare(t, ffmpeg, encode(t, ffmpeg, c.source, c.format, c.options...))
		})
	}
}
