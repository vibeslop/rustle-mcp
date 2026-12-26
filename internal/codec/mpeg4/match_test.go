package mpeg4

import (
	"bytes"
	"math"
	"math/rand"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// samples cuts a stream after each picture.
func samples(stream []byte, starts func(at []byte) (starts, picture bool)) (out [][]byte) {
	from, had := 0, false
	for at := range len(stream) - 4 {
		if start, picture := starts(stream[at:]); start {
			if had {
				out = append(out, stream[from:at])
				from, had = at, false
			}
			had = had || picture
		}
	}
	return append(out, stream[from:])
}

func mpeg4Starts(at []byte) (bool, bool) {
	if at[0] != 0 || at[1] != 0 || at[2] != 1 {
		return false, false
	}
	return true, at[3] == 0xb6
}

func h263Starts(at []byte) (bool, bool) {
	picture := at[0] == 0 && at[1] == 0 && at[2]&0xfc == 0x80
	return picture, picture
}

func frames(t testing.TB, d codec.Video, samples [][]byte) (out [][]byte) {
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
	for i, s := range samples {
		pictures, err := d.Decode(s, int64(i), false)
		if err != nil {
			t.Errorf("sample %d of %d: %v", i, len(samples), err)
			return
		}
		take(pictures)
	}
	take(d.Flush())
	return out
}

func near(a, b []byte) float64 {
	sum := 0
	for i := range a {
		d := int(a[i]) - int(b[i])
		sum += d * d
	}
	if sum == 0 {
		return 100
	}
	return 10 * math.Log10(255*255*float64(len(a))/float64(sum))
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
		phone  = "testsrc2=s=352x288:r=30:d=1"
	)
	for _, c := range []struct{ name, source, options string }{
		{"one intra", test, "-c:v mpeg4 -g 1 -qscale:v 2"},
		{"predicted", test, "-c:v mpeg4 -bf 0 -qscale:v 4"},
		{"four vectors", zoom, "-c:v mpeg4 -bf 0 -flags +mv4 -qscale:v 3"},
		{"both ways", zoom, "-c:v mpeg4 -bf 2 -qscale:v 3"},
		{"both ways, four", zoom, "-c:v mpeg4 -bf 2 -flags +mv4 -qscale:v 3"},
		{"quarters", zoom, "-c:v mpeg4 -bf 0 -flags +qpel -qscale:v 3"},
		{"everything", zoom, "-c:v mpeg4 -bf 2 -flags +qpel+mv4+aic -trellis 1 -mbd rd -qscale:v 3"},
		{"noise", noisy, "-c:v mpeg4 -bf 2 -flags +qpel+mv4+aic -qscale:v 2"},
		{"weights", noisy, "-c:v mpeg4 -bf 2 -mpeg_quant 1 -qscale:v 2"},
		{"coarse", noisy, "-c:v mpeg4 -bf 2 -flags +aic -qscale:v 28"},
		{"varied", noisy, "-c:v mpeg4 -bf 2 -flags +mv4 -b:v 900k -lumi_mask 0.3"},
		{"interlaced", fields, "-c:v mpeg4 -bf 0 -flags +ilme+ildct -qscale:v 3"},
		{"interlaced both ways", fields, "-c:v mpeg4 -bf 2 -flags +ilme+ildct -alternate_scan 1 -qscale:v 3"},
		{"interlaced quarters", fields, "-c:v mpeg4 -bf 2 -flags +ilme+ildct+qpel+mv4 -qscale:v 3"},
		{"packets", zoom, "-c:v mpeg4 -bf 0 -ps 300 -qscale:v 3"},
		{"packets both ways", zoom, "-c:v mpeg4 -bf 2 -ps 300 -flags +mv4+aic -qscale:v 3"},
		{"parted", zoom, "-c:v mpeg4 -bf 0 -ps 300 -data_partitioning 1 -flags +mv4+aic -qscale:v 3"},
		{"parted, varied", noisy, "-c:v mpeg4 -bf 0 -ps 300 -data_partitioning 1 -lumi_mask 0.3 -b:v 700k"},
		{"large", "testsrc2=s=1920x1080:r=30:d=0.4", "-c:v mpeg4 -bf 2 -b:v 20M"},
		{"H.263", phone, "-c:v h263 -qscale:v 3"},
		{"H.263, noise", phone + ",noise=alls=40:allf=t", "-c:v h263 -b:v 900k"},
		{"H.263, coarse", phone, "-c:v h263 -qscale:v 25"},
		{"H.263, packets", phone, "-c:v h263 -ps 300 -qscale:v 5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			format, starts := "m4v", mpeg4Starts
			d, _ := New(nil)
			if strings.Contains(c.options, "h263") {
				format, starts = "h263", h263Starts
				d, _ = H263(nil)
			}
			args := append([]string{"-v", "error", "-f", "lavfi", "-i", c.source, "-pix_fmt", "yuv420p"}, strings.Fields(c.options)...)
			stream, err := exec.Command(ffmpeg, append(args, "-f", format, "-")...).Output()
			if err != nil {
				t.Skipf("this ffmpeg can't: %v", err)
			}
			command := exec.Command(ffmpeg, "-v", "error", "-threads", "1", "-idct", "faani", "-f", format, "-i", "-", "-pix_fmt", "yuv420p", "-fps_mode", "passthrough", "-f", "rawvideo", "-")
			command.Stdin = bytes.NewReader(stream)
			want, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			got := frames(t, d, samples(stream, starts))
			compare(t, got, want)
		})
	}
}

func compare(t *testing.T, got [][]byte, want []byte) {
	if len(got) == 0 {
		t.Fatal("no pictures")
	}
	size := len(got[0])
	for i, frame := range got {
		if len(want) < (i+1)*size {
			break
		}
		if db := near(frame, want[i*size:][:size]); db < 48 {
			t.Errorf("picture %d: %.1f dB from ffmpeg's", i, db)
			break
		}
	}
	if len(got)*size != len(want) {
		t.Fatalf("%d pictures, ffmpeg made %.2f", len(got), float64(len(want))/float64(size))
	}
}

// Damage may cost pictures, but decoding ends, and without a crash.
func TestDamage(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	codec.Loud = true
	for i, options := range []string{
		"-c:v mpeg4 -bf 2 -flags +mv4+qpel+aic -f m4v", "-c:v mpeg4 -bf 2 -flags +ilme+ildct -f m4v",
		"-c:v mpeg4 -data_partitioning 1 -ps 100 -f m4v", "-c:v h263 -ps 100 -f h263",
	} {
		args := append([]string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=128x96:r=10:d=1"}, strings.Fields(options)...)
		stream, err := exec.Command(ffmpeg, append(args, "-")...).Output()
		if err != nil {
			t.Skipf("this ffmpeg can't: %v", err)
		}
		t.Run(options, func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewSource(int64(i)))
			for range 300 {
				s := bytes.Clone(stream)
				for range 1 + r.Intn(6) {
					at := r.Intn(len(s))
					if r.Intn(4) == 0 {
						at = r.Intn(60) // The headers matter most.
					}
					s[at] ^= 1 << r.Intn(8)
				}
				var d codec.Video = &decoder{}
				starts := mpeg4Starts
				if i == 3 {
					d, starts = &decoder{dialect: short}, h263Starts
				}
				for k, sample := range samples(s, starts) {
					pictures, _ := d.Decode(sample, int64(k), k%5 == 4)
					for _, p := range pictures {
						p.Release()
					}
				}
				for _, p := range d.Flush() {
					p.Release()
				}
			}
		})
	}
}
