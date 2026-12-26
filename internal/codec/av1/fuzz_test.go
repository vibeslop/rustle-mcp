package av1

import (
	"bytes"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// Whatever is in a stream, decoding it ends, without a panic.
func FuzzDecode(f *testing.F) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		for _, options := range []string{"-crf 50", "-g 1 -svtav1-params scm=1", "-crf 40 -svtav1-params film-grain=20:superres-mode=1:superres-denom=12", "-crf 60 -preset 3"} {
			f.Add(encode(f, ffmpeg, "testsrc2=s=128x96:r=30:d=0.4", "yuv420p", strings.Fields(options)...))
		}
	}
	codec.Loud = false
	f.Fuzz(func(t *testing.T, stream []byte) {
		video, _ := New(nil)
		d := video.(*decoder)
		d.Threads(1 + len(stream)&1*2)
		for i, s := range samples(stream) {
			pictures, _ := d.Decode(s, int64(i), i%5 == 4)
			for _, p := range pictures {
				p.Release()
			}
			if i > 12 {
				break
			}
		}
		for _, p := range d.Flush() {
			p.Release()
		}
	})
}

// A file with bytes gone wrong still gives a picture for most samples, and never a panic.
func TestDamage(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	codec.Loud = false
	defer func() { codec.Loud = true }()
	stream := encode(t, ffmpeg, "testsrc2=s=192x128:r=30:d=1", "yuv420p", "-g", "10", "-crf", "35")
	whole := samples(stream)
	random := rand.New(rand.NewPCG(1, 2))
	for try := range 150 {
		video, _ := New(nil)
		video.(*decoder).Threads(1 + try%2*3)
		count := 0
		for i, s := range whole {
			s = bytes.Clone(s)
			if i > 0 {
				for range random.IntN(4) {
					s[random.IntN(len(s))] ^= byte(1 << random.IntN(8))
				}
			}
			pictures, _ := video.Decode(s, int64(i), false)
			count += len(pictures)
			for _, p := range pictures {
				p.Release()
			}
		}
		if count += len(video.Flush()); count < len(whole)/3 {
			t.Errorf("%d pictures of %d samples", count, len(whole))
		}
	}
}
