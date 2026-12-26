package hevc

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// samples splits a stream at its access unit delimiters.
func samples(stream []byte) (out [][]byte) {
	mark := []byte{0, 0, 0, 1, 0x46, 1}
	for _, p := range bytes.Split(stream, mark)[1:] {
		out = append(out, append(bytes.Clone(mark), p...))
	}
	return out
}

// frames decodes a stream into its pictures' planes, at their own depth: a byte a sample for
// 8 bits, else two.
func frames(t testing.TB, stream []byte, threads int) (out [][]byte) {
	v, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*decoder)
	d.Threads(threads)
	take := func() {
		for _, p := range d.ready {
			p.Await(codec.Whole)
			var all []byte
			for plane := range p.planes {
				s := p.shown
				x, y, w, h := s.left, s.top, s.width-s.left-s.right, s.height-s.top-s.bottom
				if plane > 0 {
					x, y, w, h = x>>s.subX, y>>s.subY, w>>s.subX, h>>s.subY
				}
				if plane > 0 && s.chroma == 0 {
					continue
				}
				for j := range h {
					for _, v := range p.planes[plane][(y+j)*p.strides[plane]+x:][:w] {
						all = append(all, byte(v))
						if s.depth[0] > 8 {
							all = append(all, byte(v>>8))
						}
					}
				}
			}
			out = append(out, all)
			d.release(p)
		}
		d.ready = d.ready[:0]
	}
	for i, s := range samples(stream) {
		d.pts = int64(i)
		bitstream.Each(s, 0, func(nal []byte) {
			if err := d.take(nal); err != nil {
				t.Fatalf("sample %d, unit of kind %d: %v", i, nal[0]>>1, err)
			}
		})
		d.finish()
		take()
	}
	for len(d.flight) > 0 {
		d.land()
	}
	if d.failed != nil {
		t.Fatal(d.failed)
	}
	d.forget()
	take()
	return out
}

func encode(t testing.TB, ffmpeg, source, format string, options ...string) (stream []byte) {
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", format, "-c:v", "libx265"}, options...)
	command := exec.Command(ffmpeg, append(args, "-bsf:v", "hevc_metadata=aud=insert", "-f", "hevc", "-")...)
	var problems bytes.Buffer
	command.Stderr = &problems
	stream, err := command.Output()
	if err != nil {
		t.Fatalf("%v: %v %s", options, err, problems.String())
	}
	return stream
}

// compare decodes a stream here and with ffmpeg, and reports the first difference.
func compare(t *testing.T, ffmpeg, format string, stream []byte) {
	t.Helper()
	command := exec.Command(ffmpeg, "-v", "error", "-f", "hevc", "-i", "-", "-pix_fmt", format, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	command.Stdin = bytes.NewReader(stream)
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := frames(t, stream, 1)
	for i, frame := range frames(t, stream, 6) {
		if !bytes.Equal(frame, got[i]) {
			t.Fatalf("picture %d of %d differs when several are decoded at once", i, len(got))
		}
	}
	if len(got) == 0 || len(got)*len(got[0]) != len(want) {
		t.Fatalf("%d pictures, ffmpeg made %d bytes", len(got), len(want))
	}
	size := len(got[0])
	v, _ := New(nil)
	d := v.(*decoder)
	bitstream.Each(stream, 0, func(nal []byte) {
		if nal[0]>>1 == 33 {
			_ = d.parameters(nal)
		}
	})
	s := d.sequences[0]
	each := 1
	if s.depth[0] > 8 {
		each = 2
	}
	wide, high := s.width-s.left-s.right, s.height-s.top-s.bottom
	for i, frame := range got {
		w := want[i*size:][:size]
		if bytes.Equal(frame, w) {
			continue
		}
		for k := range frame {
			if frame[k] == w[k] {
				continue
			}
			count := 0
			for k := range frame {
				count += one(frame[k] != w[k])
			}
			at, plane, across := k/each, 0, wide
			if at >= wide*high {
				at -= wide * high
				across, plane = wide>>s.subX, 1
				if n := across * (high >> s.subY); at >= n {
					at, plane = at-n, 2
				}
			}
			t.Fatalf("picture %d of %d differs first in plane %d at x %d, y %d: %d, not %d; %d bytes differ", i, len(got), plane, at%across, at/across, frame[k], w[k], count)
		}
	}
}

func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	test := "testsrc2=s=322x182:r=30:d=1"
	fractal := "mandelbrot=s=320x176:r=30,trim=duration=1"
	noisy := "testsrc2=s=320x176:r=30:d=0.7,noise=alls=40:allf=t"
	fade := "testsrc2=s=320x176:r=30:d=1,fade=in:0:20"
	const usual, ten = "yuv420p", "yuv420p10le"
	for i, c := range []struct{ source, format, parameters string }{
		{test, usual, "keyint=1:no-sao=1:no-deblock=1:no-strong-intra-smoothing=1:no-signhide=1"},
		{test, usual, "keyint=1:no-sao=1:no-deblock=1"},
		{test, usual, "keyint=1:no-sao=1"},
		{test, usual, "keyint=1"},
		{noisy, usual, "keyint=1:qp=20:rd=6"},
		{test, usual, "bframes=0:ref=1:no-sao=1:no-deblock=1:no-temporal-mvp=1:max-merge=1"},
		{test, usual, "bframes=0:ref=3"},
		{test, usual, "bframes=3:no-weightb=1:no-b-pyramid=1"},
		{fractal, usual, "bframes=4"},
		{noisy, usual, "preset=slow:rect=1:amp=1:ref=5:qp=24"},
		{noisy, usual, "ctu=16:min-cu-size=8:qp=30"},
		{noisy, usual, "ctu=32:min-cu-size=16:qp=30"},
		{fade, usual, "weightp=1:weightb=1:bframes=4"},
		{noisy, usual, "slices=4"},
		{noisy, usual, "no-wpp=1:scaling-list=default"},
		{noisy, usual, "tskip=1:tu-intra-depth=4:tu-inter-depth=4:limit-tu=0:qp=16"},
		{noisy, usual, "constrained-intra=1:bframes=3"},
		{noisy, usual, "cu-lossless=1:rd=6:qp=8"},
		{noisy, usual, "lossless=1"},
		{noisy, usual, "aq-mode=3:qg-size=8:crf=26"},
		{noisy, usual, "cbqpoffs=5:crqpoffs=-6:deblock=3,-2"},
		{test, usual, "open-gop=1:keyint=10:bframes=4"},
		{noisy, usual, "pme=1:pmode=1:rskip=0:rd=6:max-merge=5:ref=6:bframes=8"},
		{test, ten, "keyint=1"},
		{noisy, ten, "bframes=4:ref=4:qp=22"},
		{fade, ten, "weightp=1:weightb=1:bframes=4"},
		{test, "yuv420p12le", "bframes=3"},
		{test, "yuv422p", "bframes=3"},
		{noisy, "yuv422p10le", "keyint=1"},
		{noisy, "yuv422p10le", "bframes=3"},
		{noisy, "yuv444p", "keyint=1"},
		{noisy, "yuv444p10le", "bframes=3:tu-intra-depth=3"},
		{test, "gray", "bframes=3"},
		{"testsrc2=s=1920x1080:r=30:d=0.3", usual, "bframes=3"},
		{"color=black:s=64x64:r=30:d=1", usual, "bframes=3"},
		{noisy, usual, "temporal-layers=3:bframes=4"},
		{noisy, usual, "qp=1"},
		{noisy, usual, "qp=51"},
	} {
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			t.Parallel()
			var preset []string
			parameters := c.parameters
			if name, rest, ok := strings.Cut(parameters, ":"); ok && strings.HasPrefix(name, "preset=") {
				preset, parameters = []string{"-preset", name[7:]}, rest
			}
			options := append(preset, "-x265-params", "log-level=none:pools=2:"+parameters)
			compare(t, ffmpeg, c.format, encode(t, ffmpeg, c.source, c.format, options...))
		})
	}
}

func BenchmarkDecode(b *testing.B) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg is not installed")
	}
	for _, format := range []string{"yuv420p", "yuv420p10le"} {
		// A picture that moves everywhere, at the bitrate phones record at.
		stream := encode(b, ffmpeg, "mandelbrot=s=1920x1080:r=30:start_scale=0.5,noise=alls=6:allf=t,trim=duration=1", format, "-preset", "fast", "-b:v", "8M")
		for _, threads := range []int{1, 6} {
			b.Run(fmt.Sprintf("%s-%d", format, threads), func(b *testing.B) {
				n := 0
				for b.Loop() {
					d, _ := New(nil)
					d.(*decoder).Threads(threads)
					for i, s := range samples(stream) {
						pictures, err := d.Decode(s, int64(i), false)
						if err != nil {
							b.Fatal(err)
						}
						for _, p := range pictures {
							p.Release()
							n++
						}
					}
					for _, p := range d.Flush() {
						p.Release()
						n++
					}
				}
				b.ReportMetric(float64(n)/b.Elapsed().Seconds(), "pictures/s")
			})
		}
	}
}
