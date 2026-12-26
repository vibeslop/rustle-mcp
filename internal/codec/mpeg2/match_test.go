package mpeg2

import (
	"bytes"
	"math"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// samples cuts a stream ahead of each picture's headers.
func samples(stream []byte) (out [][]byte) {
	from, headers := 0, false
	for at := 0; ; at += 3 {
		k := bytes.Index(stream[at:], []byte{0, 0, 1})
		if k < 0 {
			return append(out, stream[from:])
		}
		at += k
		switch code := stream[at+3]; {
		case code == 0xb3 || code == 0xb8 || code == 0:
			if !headers && at > from {
				out = append(out, stream[from:at])
				from = at
			}
			headers = code != 0
		}
	}
}

func frames(t testing.TB, stream []byte) (out [][]byte) {
	d, _ := New(nil)
	last := int64(-1)
	take := func(pictures []*codec.Picture) {
		for _, p := range pictures {
			if p.PTS == last {
				t.Errorf("two pictures at %d", last)
			}
			last = p.PTS
			var all []byte
			for y := range p.Height {
				all = append(all, p.Y[y*p.StrideY:][:p.Width]...)
			}
			for _, plane := range [2][]byte{p.U, p.V} {
				for y := range (p.Height + 1) / 2 {
					all = append(all, plane[y*p.StrideC:][:(p.Width+1)/2]...)
				}
			}
			out = append(out, all)
			p.Release()
		}
	}
	for i, s := range samples(stream) {
		pictures, err := d.Decode(s, int64(i), false)
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		take(pictures)
	}
	take(d.Flush())
	return out
}

// The standard lets transforms differ by a little, so pictures are compared by how close
// they are to what ffmpeg makes with an exact one.
func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	const (
		test   = "testsrc2=s=322x182:r=30:d=1"
		noisy  = "testsrc2=s=320x176:r=30:d=0.7,noise=alls=40:allf=t"
		fields = "testsrc2=s=352x288:r=50:d=1,interlace"
		zoom   = "mandelbrot=s=320x176:r=30,trim=duration=1"
	)
	for _, c := range []struct{ name, source, options string }{
		{"one intra", test, "-c:v mpeg2video -g 1 -qscale:v 2"},
		{"predicted", test, "-c:v mpeg2video -bf 0 -qscale:v 4"},
		{"both ways", zoom, "-c:v mpeg2video -bf 2 -qscale:v 3"},
		{"noise", noisy, "-c:v mpeg2video -bf 2 -qscale:v 2 -intra_vlc 1 -non_linear_quant 1"},
		{"coarse", noisy, "-c:v mpeg2video -bf 2 -qscale:v 28"},
		{"interlaced", fields, "-c:v mpeg2video -bf 2 -flags +ilme+ildct -alternate_scan 1 -qscale:v 3"},
		{"interlaced 4:2:2", fields, "-c:v mpeg2video -bf 2 -flags +ilme+ildct -pix_fmt yuv422p -qscale:v 3"},
		{"4:2:2", test, "-c:v mpeg2video -bf 2 -pix_fmt yuv422p -qscale:v 3 -dc 10"},
		{"precise", test, "-c:v mpeg2video -bf 2 -qscale:v 2 -dc 10"},
		{"old", test, "-c:v mpeg1video -bf 0 -qscale:v 3"},
		{"old both ways", zoom, "-c:v mpeg1video -bf 2 -qscale:v 2"},
		{"old noise", noisy, "-c:v mpeg1video -bf 2 -qscale:v 2"},
		{"large", "testsrc2=s=1920x1080:r=30:d=0.4", "-c:v mpeg2video -bf 2 -b:v 20M"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			args := append([]string{"-v", "error", "-f", "lavfi", "-i", c.source, "-pix_fmt", "yuv420p"}, strings.Fields(c.options)...)
			format := "mpeg2video"
			if strings.Contains(c.options, "mpeg1") {
				format = "mpeg1video"
			}
			stream, err := exec.Command(ffmpeg, append(args, "-f", format, "-")...).Output()
			if err != nil {
				t.Skipf("this ffmpeg can't: %v", err)
			}
			wide := strings.Contains(c.options, "422")
			output := "yuv420p"
			if wide {
				output = "yuv422p"
			}
			command := exec.Command(ffmpeg, "-v", "error", "-idct", "faani", "-f", "mpegvideo", "-i", "-", "-pix_fmt", output, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
			command.Stdin = bytes.NewReader(stream)
			want, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			got := frames(t, stream)
			d := &decoder{}
			units(stream[:200], func(code byte, body []byte) { _ = d.unit(code, body) })
			w, h := d.seq.width, d.seq.height
			luma := w * h
			size := luma + 2*((w+1)/2)*((h+1)/2)
			if wide {
				size = luma + 2*((w+1)/2)*h
			}
			if len(got)*size != len(want) {
				t.Fatalf("%d pictures, ffmpeg made %.2f", len(got), float64(len(want))/float64(size))
			}
			for i, frame := range got {
				w := want[i*size:][:size]
				if wide { // Its chroma is halved here.
					w, frame = w[:luma], frame[:luma]
				}
				if db := near(frame, w); db < 48 {
					t.Fatalf("picture %d: %.1f dB from ffmpeg's", i, db)
				}
			}
		})
	}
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
		for _, o := range []string{"-c:v mpeg2video -flags +ilme+ildct", "-c:v mpeg1video"} {
			format := "mpeg2video"
			if strings.Contains(o, "mpeg1") {
				format = "mpeg1video"
			}
			stream, _ := exec.Command(ffmpeg, append(append([]string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x64:r=30:d=0.3", "-bf", "2"}, strings.Fields(o)...), "-f", format, "-")...).Output()
			f.Add(stream)
		}
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		d, _ := New(nil)
		for i, s := range samples(stream) {
			pictures, _ := d.Decode(s, int64(i), i%5 == 4)
			if w := d.(*decoder).seq; w.width*w.height > 1<<20 {
				return
			}
			for _, p := range pictures {
				p.Release()
			}
		}
		d.Flush()
	})
}
