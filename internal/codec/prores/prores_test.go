package prores

import (
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// frames cuts what ffmpeg wrote, frame after frame, by the size each begins with.
func frames(raw []byte) (out [][]byte) {
	for len(raw) >= 8 {
		n := int(binary.BigEndian.Uint32(raw))
		if n < 8 || n > len(raw) {
			return append(out, raw)
		}
		out, raw = append(out, raw[:n]), raw[n:]
	}
	return out
}

// Transforms may round differently, so pictures are compared by how close they are to ffmpeg's.
func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	for _, c := range []struct{ name, source, options, format string }{
		{"standard", "testsrc2=s=322x182:r=30:d=0.4", "-profile:v 2", "yuv422p"},
		{"proxy", "mandelbrot=s=640x360,trim=duration=0.3", "-profile:v 0", "yuv422p"},
		{"high", "testsrc2=s=336x176:r=30:d=0.4,noise=alls=40:allf=t", "-profile:v 3", "yuv422p"},
		{"coarse", "testsrc2=s=320x176:r=30:d=0.4,noise=alls=40:allf=t", "-profile:v 0 -qscale:v 30", "yuv422p"},
		{"interlaced", "testsrc2=s=720x486:r=60:d=0.4,interlace", "-profile:v 2 -flags +ildct", "yuv422p"},
		{"bottom first", "testsrc2=s=720x576:r=50:d=0.4,interlace=scan=bff,setfield=bff", "-profile:v 2 -flags +ildct", "yuv422p"},
		{"4:4:4", "testsrc2=s=350x190:r=30:d=0.4", "-profile:v 4 -pix_fmt yuv444p10le", "yuv444p"},
		{"with alpha", "testsrc2=s=320x176:r=30:d=0.4", "-profile:v 4 -pix_fmt yuva444p10le", "yuv444p"},
		{"small slices", "testsrc2=s=320x176:r=30:d=0.4", "-mbs_per_slice 1", "yuv422p"},
		{"large", "testsrc2=s=1920x1080:r=30:d=0.1", "-profile:v 3", "yuv422p"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "a.mov")
			run := func(args ...string) []byte {
				out, err := exec.Command(ffmpeg, append([]string{"-v", "error"}, args...)...).Output()
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			args := append([]string{"-f", "lavfi", "-i", c.source, "-pix_fmt", "yuv422p10le", "-c:v", "prores_ks"}, strings.Fields(c.options)...)
			run(append(args, path)...)
			want := run("-i", path, "-pix_fmt", c.format+"10le", "-f", "rawvideo", "-")
			d, _ := New(nil)
			d.(codec.Threaded).Threads(4)
			for i, frame := range frames(run("-i", path, "-c", "copy", "-f", "rawvideo", "-")) {
				pictures, err := d.Decode(frame, int64(i), false)
				if err != nil {
					t.Fatal(err)
				}
				p := pictures[0]
				if p.Whole != (c.format == "yuv444p") || p.Interlaced != strings.Contains(c.options, "ildct") {
					t.Fatalf("whole %v, interlaced %v", p.Whole, p.Interlaced)
				}
				f := &codec.Deep{Width: p.Width, Height: p.Height, SubX: one(!p.Whole), Depth: [3]int{10, 10, 10}, Lined: p.Interlaced}
				for k := range f.Planes {
					w := p.Width
					if k > 0 && !p.Whole {
						w = (w + 1) / 2
					}
					f.Planes[k], f.Strides[k] = make([]uint16, w*p.Height), w
					for x := range f.Planes[k] {
						f.Planes[k][x] = binary.LittleEndian.Uint16(want[2*x:])
					}
					want = want[2*len(f.Planes[k]):]
				}
				var buffers codec.Buffers
				theirs := buffers.Picture(f)
				for k, plane := range [3][2][]byte{{p.Y, theirs.Y}, {p.U, theirs.U}, {p.V, theirs.V}} {
					if db := near(plane[0], plane[1]); db < 50 {
						t.Fatalf("frame %d, plane %d: %.1f dB from ffmpeg's", i, k, db)
					}
				}
				p.Release()
			}
			if len(want) > 0 {
				t.Fatalf("%d bytes more from ffmpeg", len(want))
			}
		})
	}
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

func near(a, b []byte) float64 {
	sum := 0.0
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		sum += d * d
	}
	return 10 * math.Log10(255*255/(sum/float64(len(a))+1e-9))
}

func FuzzDecode(f *testing.F) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		for _, options := range []string{"-profile:v 2 -flags +ildct", "-profile:v 4 -pix_fmt yuva444p10le"} {
			path := filepath.Join(os.TempDir(), "fuzz.mov")
			args := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=64x64:d=0.1", "-c:v", "prores_ks", "-pix_fmt", "yuv422p10le"}, strings.Fields(options)...)
			_ = exec.Command(ffmpeg, append(args, path)...).Run()
			raw, _ := exec.Command(ffmpeg, "-v", "error", "-i", path, "-c", "copy", "-f", "rawvideo", "-").Output()
			_ = os.Remove(path)
			f.Add(raw)
		}
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		codec.Loud = true
		d, _ := New(nil)
		for i, frame := range frames(raw) {
			pictures, _ := d.Decode(frame, int64(i), false)
			for _, p := range pictures {
				p.Release()
			}
			if i > 5 {
				break
			}
		}
	})
}
