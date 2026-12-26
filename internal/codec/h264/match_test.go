package h264

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// samples splits a stream at its access unit delimiters.
func samples(stream []byte) (out [][]byte) {
	parts := bytes.Split(stream, []byte{0, 0, 0, 1, 9})
	for _, p := range parts[1:] {
		out = append(out, append([]byte{0, 0, 0, 1, 9}, p...))
	}
	return out
}

// frames decodes a stream into the rows of its pictures' planes.
func frames(t testing.TB, stream []byte, threads int) (out [][]byte) {
	d, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	d.(*decoder).Threads(threads)
	last := int64(-1)
	take := func(pictures []*codec.Picture) {
		for _, p := range pictures {
			if p.PTS < 0 || last == p.PTS {
				t.Errorf("picture %d has time %d after %d", len(out), p.PTS, last)
			}
			last = p.PTS
			var all []byte
			for y := range p.Height {
				all = append(all, p.Y[y*p.StrideY:][:p.Width]...)
			}
			wide, high := (p.Width+1)/2, (p.Height+1)/2
			if p.Whole {
				wide, high = p.Width, p.Height
			}
			for _, plane := range [2][]byte{p.U, p.V} {
				for y := range high {
					all = append(all, plane[y*p.StrideC:][:wide]...)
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

// format is the pixel format that options ask for.
func format(options []string) string {
	if i := slices.Index(options, "-pix_fmt"); i >= 0 {
		return options[i+1]
	}
	return "yuv420p"
}

func encode(t testing.TB, ffmpeg, source string, options ...string) (stream []byte) {
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", format(options), "-c:v", "libx264"}, options...)
	stream, err := exec.Command(ffmpeg, append(args, "-bsf:v", "h264_metadata=aud=insert", "-f", "h264", "-")...).Output()
	if err != nil {
		t.Fatalf("%v: %v", options, err)
	}
	return stream
}

// eightBits turns ffmpeg's pictures of any format into those that decoders give out.
func eightBits(raw []byte, format string, wide, high int, lined bool) (out []byte) {
	f := &codec.Deep{Width: wide, Height: high, SubX: 1, SubY: 1, Depth: [3]int{8, 8, 8}, Lined: lined}
	if strings.HasSuffix(format, "10le") {
		f.Depth = [3]int{10, 10, 10}
	}
	switch {
	case strings.Contains(format, "422"):
		f.SubY = 0
	case strings.Contains(format, "444"):
		f.SubX, f.SubY = 0, 0
	}
	var buffers codec.Buffers
	for len(raw) > 0 {
		for k := range f.Planes {
			w, h := wide, high
			if k > 0 {
				w, h = (w+f.SubX)>>f.SubX, (h+f.SubY)>>f.SubY
			}
			f.Strides[k] = w
			if k > 0 && strings.HasPrefix(format, "gray") {
				break
			}
			plane := make([]uint16, w*h)
			for i := range plane {
				if f.Depth[0] == 8 {
					plane[i], raw = uint16(raw[0]), raw[1:]
				} else {
					plane[i], raw = binary.LittleEndian.Uint16(raw), raw[2:]
				}
			}
			f.Planes[k] = plane
		}
		p := buffers.Picture(f)
		out = append(append(append(out, p.Y...), p.U...), p.V...)
	}
	return out
}

// compare decodes a stream here and with ffmpeg, and reports the first difference.
func compare(t *testing.T, ffmpeg, format string, stream []byte) {
	t.Helper()
	command := exec.Command(ffmpeg, "-v", "error", "-f", "h264", "-i", "-", "-pix_fmt", format, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	command.Stdin = bytes.NewReader(stream)
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	d := &decoder{}
	for _, nal := range units(stream) {
		if nal[0]&31 == 7 {
			_ = d.parameters(nal)
			break
		}
	}
	s := d.sequences[0]
	wide, high := s.mbWidth*16-s.left-s.right, s.mbHeight*16-s.top-s.bottom
	if format != "yuv420p" {
		want = eightBits(want, format, wide, high, s.fields)
	}
	got := frames(t, stream, 1)
	for i, frame := range frames(t, stream, 6) {
		if i >= len(got) || !bytes.Equal(frame, got[i]) {
			t.Fatalf("picture %d is another with several threads", i)
		}
	}
	if len(got) == 0 || len(got)*len(got[0]) != len(want) {
		t.Fatalf("%d pictures, ffmpeg made %d bytes", len(got), len(want))
	}
	size := len(got[0])
	for i, frame := range got {
		if w := want[i*size:][:size]; !bytes.Equal(frame, w) {
			for k := range frame {
				if frame[k] != w[k] {
					count := 0
					for k := range frame {
						count += one(frame[k] != w[k])
					}
					t.Fatalf("picture %d differs first at x %d, y %d (byte %d): %d, not %d; %d bytes differ", i, k%wide, k/wide, k, frame[k], w[k], count)
				}
			}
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
	// What moves in the second field is further than in the first.
	moving := "testsrc2=s=320x192:r=50:d=1.2,noise=alls=9:allf=t,interlace"
	fade := "testsrc2=s=320x176:r=30:d=1,fade=in:0:20"
	for i, c := range []struct{ source, options string }{
		{test, "-profile:v baseline -bf 0 -g 1 -x264-params partitions=none"},
		{test, "-profile:v baseline -bf 0 -g 1"},
		{noisy, "-profile:v baseline -bf 0 -g 1 -qp 20"},
		{test, "-profile:v baseline -refs 1 -x264-params partitions=none:no-deblock=1"},
		{test, "-profile:v baseline -refs 3"},
		{noisy, "-profile:v baseline -preset veryslow"},
		{test, "-profile:v main -bf 0 -g 1"},
		{test, "-profile:v main -bf 0 -refs 4"},
		{test, "-profile:v main -bf 3 -x264-params weightb=0:direct=spatial:b-pyramid=none"},
		{fractal, "-profile:v main -bf 3 -x264-params weightb=0:direct=temporal:b-pyramid=none"},
		{fractal, "-profile:v main -bf 5 -preset veryslow -x264-params cabac=0"},
		{fade, "-profile:v main -bf 3 -preset slower -weightp 2"},
		{test, "-profile:v high -bf 0 -g 1"},
		{noisy, "-profile:v high -bf 0 -g 1 -x264-params cabac=0"},
		{fractal, "-profile:v high -preset medium"},
		{noisy, "-profile:v high -preset veryslow -qp 12"},
		{noisy, "-profile:v high -preset slow -qp 40"},
		{fade, "-profile:v high -preset veryslow -bf 8 -refs 16"},
		{fractal, "-profile:v high -x264-params cqm=jvt:slices=4:deblock=3,-3"},
		{noisy, "-profile:v high -preset slow -x264-params cabac=0:slices=5"},
		{test, "-profile:v high -x264-params open-gop=1:keyint=10:bframes=4:b-pyramid=normal"},
		{noisy, "-profile:v high -intra-refresh 1 -g 10 -x264-params constrained-intra=1"},
		{"testsrc2=s=1920x1080:r=30:d=0.3", "-profile:v high -preset faster"},
		{"color=black:s=64x64:r=30:d=1", "-profile:v high"},
		{noisy, "-qp 1 -profile:v high"},
		{noisy, "-qp 51"},
		{fractal, "-tune animation -preset veryslow"},
		{fractal, "-tune zerolatency"},
		{test, "-x264-params ref=5:mixed-refs=1:direct=auto:frame-packing=3"},
		{noisy, "-x264-params b-adapt=2:bframes=16:ref=16:b-pyramid=strict"},
		{noisy, "-x264-params bframes=2:direct=temporal:ref=6:no-8x8dct=1"},
		// Fields and macroblocks of fields.
		{moving, "-flags +ildct+ilme"},
		{moving, "-flags +ildct+ilme -x264-params bff=1:cabac=0:bframes=3"},
		{moving, "-flags +ildct+ilme -preset veryslow -x264-params direct=temporal:weightb=1:slices=3"},
		{moving, "-flags +ildct+ilme -preset slow -qp 14 -x264-params direct=spatial:constrained-intra=1"},
		{noisy, "-x264-params fake-interlaced=1"},
		// Other samples.
		{test, "-pix_fmt yuv420p10le"},
		{noisy, "-pix_fmt yuv420p10le -preset veryslow -qp 4"},
		{fade, "-pix_fmt yuv420p10le -preset slower -weightp 2"},
		{moving, "-pix_fmt yuv420p10le -flags +ildct+ilme"},
		{test, "-pix_fmt yuv422p"},
		{noisy, "-pix_fmt yuv422p -x264-params cabac=0 -qp 16"},
		{moving, "-pix_fmt yuv422p10le -flags +ildct+ilme -preset slow"},
		{noisy, "-pix_fmt yuv422p10le -g 1 -x264-params cabac=0"},
		{test, "-pix_fmt yuv444p"},
		{noisy, "-pix_fmt yuv444p -x264-params cabac=0"},
		{noisy, "-pix_fmt yuv444p -preset veryslow -x264-params cqm=jvt"},
		{noisy, "-pix_fmt yuv444p10le -preset slow -qp 20"},
		{moving, "-pix_fmt yuv444p -flags +ildct+ilme"},
		{test, "-pix_fmt gray"},
		{noisy, "-pix_fmt gray10le -preset slow"},
		// Lossless.
		{test, "-qp 0"},
		{noisy, "-qp 0 -preset ultrafast"},
		{test, "-pix_fmt yuv444p -qp 0 -preset slow"},
		{noisy, "-pix_fmt yuv422p -qp 0 -x264-params cabac=0"},
		{moving, "-pix_fmt yuv420p10le -qp 0 -flags +ildct+ilme"},
	} {
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			t.Parallel()
			options := strings.Fields(c.options)
			compare(t, ffmpeg, format(options), encode(t, ffmpeg, c.source, options...))
		})
	}
}
