package vp9

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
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

// frames decodes a stream into its pictures' planes, at their own depth: a byte a sample for
// 8 bits, else two.
func frames(t testing.TB, stream []byte) (out [][]byte, first layout) {
	d := &decoder{}
	for i, s := range samples(stream) {
		for _, data := range split(s) {
			p, err := d.frame(data, false)
			if err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
			if p == nil {
				continue
			}
			var all []byte
			for plane := range p.planes {
				w, h := p.width, p.height
				if plane > 0 {
					w, h = (w+p.subX)>>p.subX, (h+p.subY)>>p.subY
				}
				for j := range h {
					for _, v := range p.planes[plane][j*p.strides[plane]:][:w] {
						all = append(all, byte(v))
						if p.depth > 8 {
							all = append(all, byte(v>>8))
						}
					}
				}
			}
			if out == nil {
				first = p.layout
			}
			out = append(out, all)
			d.release(p)
		}
	}
	return out, first
}

func encode(t testing.TB, ffmpeg, source, format string, options ...string) (stream []byte) {
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", format, "-c:v", "libvpx-vp9"}, options...)
	if i := slices.Index(args, "-twice"); i >= 0 {
		// Only with a second pass does the encoder look ahead, for frames that aren't shown
		// and blocks predicted from two.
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

// compare decodes a stream here and with ffmpeg, and reports the first difference.
func compare(t *testing.T, ffmpeg, format string, stream []byte) {
	t.Helper()
	command := exec.Command(ffmpeg, "-v", "error", "-f", "ivf", "-i", "-", "-pix_fmt", format, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	command.Stdin = bytes.NewReader(stream)
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, l := frames(t, stream)
	if len(got) == 0 || len(got)*len(got[0]) != len(want) {
		t.Fatalf("%d pictures, ffmpeg made %d bytes", len(got), len(want))
	}
	size := len(got[0])
	each := 1
	if l.depth > 8 {
		each = 2
	}
	for i, frame := range got {
		w := want[i*size:][:size]
		if bytes.Equal(frame, w) {
			continue
		}
		count, first := 0, -1
		for k := range frame {
			if frame[k] != w[k] {
				if count++; first < 0 {
					first = k
				}
			}
		}
		at, plane, across := first/each, 0, l.width
		if at >= l.width*l.height {
			at -= l.width * l.height
			across, plane = (l.width+l.subX)>>l.subX, 1
			if n := across * ((l.height + l.subY) >> l.subY); at >= n {
				at, plane = at-n, 2
			}
		}
		t.Fatalf("picture %d of %d differs first in plane %d at x %d, y %d: %d, not %d; %d bytes differ", i, len(got), plane, at%across, at/across, frame[first], w[first], count)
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
	const usual, ten = "yuv420p", "yuv420p10le"
	for i, c := range []struct{ source, format, options string }{
		{test, usual, "-g 1 -b:v 0 -crf 30"},
		{noisy, usual, "-g 1 -b:v 0 -crf 10"},
		{test, usual, "-b:v 0 -crf 30 -auto-alt-ref 0 -lag-in-frames 0"},
		{test, usual, "-b:v 0 -crf 30"},
		{fractal, usual, "-b:v 300k"},
		{noisy, usual, "-b:v 0 -crf 20"},
		{noisy, usual, "-b:v 0 -crf 55 -deadline best -cpu-used 0"},
		{noisy, usual, "-lossless 1"},
		{noisy, usual, "-b:v 0 -crf 30 -error-resilient 1"},
		{fractal, usual, "-b:v 0 -crf 30 -frame-parallel 1"},
		{fractal, usual, "-b:v 0 -crf 30 -aq-mode 1"},
		{noisy, usual, "-b:v 200k -aq-mode 3 -deadline realtime -cpu-used 5 -lag-in-frames 0"},
		{fractal, usual, "-b:v 0 -crf 30 -aq-mode 2"},
		{"mandelbrot=s=1280x360:r=30,trim=duration=0.4", usual, "-b:v 0 -crf 35 -tile-columns 2 -tile-rows 2"},
		{"testsrc2=s=1920x1080:r=30:d=0.3", usual, "-b:v 0 -crf 30 -cpu-used 4"},
		{test, ten, "-b:v 0 -crf 30 -profile:v 2"},
		{noisy, ten, "-b:v 0 -crf 15 -profile:v 2"},
		{fractal, "yuv420p12le", "-b:v 0 -crf 25 -profile:v 2"},
		{fractal, "yuv444p", "-b:v 0 -crf 25 -profile:v 1"},
		{noisy, "yuv422p", "-b:v 0 -crf 25 -profile:v 1 -deadline best -cpu-used 0"},
		{noisy, "yuv440p", "-b:v 0 -crf 25 -profile:v 1 -deadline best -cpu-used 0"},
		{noisy, "yuv444p10le", "-b:v 0 -crf 25 -profile:v 3"},
		{noisy, "gbrp", "-b:v 0 -crf 25 -profile:v 1"},
		{test, usual, "-twice -b:v 0 -crf 30 -frame-parallel 0 -auto-alt-ref 1 -lag-in-frames 16"},
		{noisy, usual, "-twice -b:v 0 -crf 40 -frame-parallel 0 -auto-alt-ref 1 -lag-in-frames 16 -arnr-strength 3 -arnr-maxframes 7"},
		{fractal, usual, "-twice -b:v 0 -crf 24 -frame-parallel 0 -auto-alt-ref 6 -lag-in-frames 25 -deadline best -cpu-used 0"},
		{fractal, usual, "-twice -b:v 250k -frame-parallel 1 -auto-alt-ref 1 -lag-in-frames 25 -aq-mode 2"},
		{noisy, "yuv444p10le", "-twice -b:v 0 -crf 35 -frame-parallel 0 -auto-alt-ref 1 -lag-in-frames 16 -profile:v 3"},
		{fractal, usual, "-b:v 0 -crf 30 -frame-parallel 0 -g 7"},
		{noisy, usual, "-b:v 200k -frame-parallel 0 -deadline realtime -cpu-used 8 -lag-in-frames 0 -aq-mode 3"},
		{"testsrc2=s=66x34:r=30:d=1", usual, "-b:v 0 -crf 30"},
		{"testsrc2=s=17x9:r=30:d=1", usual, "-b:v 0 -crf 30"},
		{"color=black:s=64x64:r=30:d=1", usual, "-b:v 0 -crf 30"},
		{noisy, usual, "-b:v 0 -crf 30 -sharpness 6"},
		{noisy, usual, "-qmin 0 -qmax 2 -b:v 20M"},
		{noisy, usual, "-qmin 63 -qmax 63 -b:v 10k"},
		{test, usual, "-b:v 0 -crf 30 -tune-content screen -deadline realtime -cpu-used 5"},
	} {
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			t.Parallel()
			if c.format == "gbrp" {
				t.Skip("ffmpeg gives its planes in another order")
			}
			options := append([]string{"-threads", "2", "-cpu-used", "3"}, strings.Fields(c.options)...)
			compare(t, ffmpeg, c.format, encode(t, ffmpeg, c.source, c.format, options...))
		})
	}
}

// resize gives a frame another size than those it is predicted from, by rewriting its header.
// What follows then decodes to nonsense, but to the same nonsense everywhere.
func resize(t *testing.T, frame []byte, width, height int) []byte {
	var bits []byte
	for _, b := range frame {
		for i := range 8 {
			bits = append(bits, b>>(7-i)&1)
		}
	}
	d := &decoder{}
	for i := range d.slots {
		d.slots[i] = &picture{layout: layout{width: 320, height: 176, depth: 8, subX: 1, subY: 1}}
	}
	d.before.layout = d.slots[0].layout
	h, size, err := d.header(frame)
	if err != nil || h.key || h.only {
		t.Fatal("not a frame to resize", err)
	}
	at := 2 + 2 + 1 + 1 + 1 + 1 + 8 + 3*4
	if !h.show {
		at++
	}
	if !h.resilient {
		at += 2
	}
	if bits[at] != 1 {
		t.Fatal("the frame has its size already")
	}
	head := append(slices.Clone(bits[:at]), 0, 0, 0)
	for _, v := range []int{width - 1, height - 1} {
		for i := range 16 {
			head = append(head, byte(v>>(15-i)&1))
		}
	}
	// Up to seven padding bits can follow the 16-bit size.
	end := size*8 - 7
	for ; end <= size*8; end++ {
		r := bitstream.Reader{Data: frame, At: end - 16}
		if r.U(16) == uint32(h.compressed) {
			break
		}
	}
	if end > size*8 {
		t.Fatal("compressed header size missing")
	}
	head = append(head, bits[at+1:end]...)
	for len(head)%8 != 0 {
		head = append(head, 0)
	}
	out := make([]byte, len(head)/8)
	for i, b := range head {
		out[i/8] |= b << (7 - i%8)
	}
	out = append(out, frame[size:]...)
	return append(out, make([]byte, 40000)...) // a larger frame needs more to read
}

func TestReferencesOfAnotherSize(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	stream := encode(t, ffmpeg, "testsrc2=s=320x176:r=30:d=0.4", "yuv420p", "-b:v", "0", "-crf", "40", "-auto-alt-ref", "0", "-lag-in-frames", "0")
	// Sizes at which the nonsense has no coefficients too large for the format.
	for _, size := range [][2]int{{160, 88}, {161, 89}, {240, 134}, {300, 200}, {310, 99}, {319, 175}, {321, 177}, {440, 88}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			file := bytes.Clone(stream[:32])
			for i, s := range samples(stream) {
				if i == 2 {
					s = resize(t, s, size[0], size[1])
				}
				file = binary.LittleEndian.AppendUint32(file, uint32(len(s)))
				file = append(binary.LittleEndian.AppendUint64(file, uint64(i)), s...)
			}
			command := exec.Command(ffmpeg, "-v", "error", "-f", "ivf", "-i", "-", "-fps_mode", "passthrough", "-noautoscale", "-f", "rawvideo", "-")
			command.Stdin = bytes.NewReader(file)
			want, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			got, _ := frames(t, file)
			if len(got) != 12 || !bytes.Equal(slices.Concat(got...), want) {
				t.Errorf("%d pictures differ from ffmpeg's", len(got))
			}
		})
	}
}

// Leaving out the pictures nobody will see changes none of the others.
func TestSkipping(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	for _, options := range []string{
		"-twice -b:v 200k -frame-parallel 0 -auto-alt-ref 6 -lag-in-frames 25",
		"-b:v 200k -aq-mode 3 -deadline realtime -cpu-used 5 -lag-in-frames 0 -ts-parameters ts_number_layers=3:ts_target_bitrate=50,100,200:ts_rate_decimator=4,2,1:ts_periodicity=4:ts_layer_id=0,2,1,2:ts_layering_mode=3",
	} {
		stream := encode(t, ffmpeg, "mandelbrot=s=320x176:r=30,trim=duration=1", "yuv420p", strings.Fields(options)...)
		decode := func(every int) (out [][]byte) {
			d, _ := New(nil)
			for i, s := range samples(stream) {
				pictures, err := d.Decode(s, int64(i), i%every != 0)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range pictures {
					if p.PTS != int64(i) {
						t.Errorf("picture %d has the time %d", i, p.PTS)
					}
					out = append(out, slices.Concat(p.Y, p.U, p.V))
					p.Release()
				}
			}
			return out
		}
		all, some := decode(1), decode(5)
		if len(all) != 30 || len(some) != 6 {
			t.Fatalf("%d pictures, and %d of them", len(all), len(some))
		}
		for i := range some {
			if !bytes.Equal(some[i], all[i*5]) {
				t.Errorf("picture %d differs when those before it are skipped", i*5)
			}
		}
	}
}

func BenchmarkDecode(b *testing.B) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg is not installed")
	}
	// A picture that moves everywhere, at about the bitrate of YouTube's.
	stream := encode(b, ffmpeg, "mandelbrot=s=1920x1080:r=30:start_scale=0.5,noise=alls=6:allf=t,trim=duration=1", "yuv420p", "-deadline", "realtime", "-cpu-used", "6", "-row-mt", "1", "-threads", "4", "-b:v", "4M")
	n := 0
	for b.Loop() {
		d, _ := New(nil)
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
	}
	b.ReportMetric(float64(n)/b.Elapsed().Seconds(), "pictures/s")
}
