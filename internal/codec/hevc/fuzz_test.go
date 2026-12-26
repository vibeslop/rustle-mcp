package hevc

import (
	"bytes"
	"math/rand/v2"
	"os/exec"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// Whatever is in a stream, decoding it ends, without a panic.
func FuzzDecode(f *testing.F) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		for _, options := range [][2]string{
			{"yuv420p", "bframes=3:slices=2:ref=3"}, {"yuv422p10le", "tskip=1:cu-lossless=1:keyint=4"}, {"yuv420p", "weightb=1:constrained-intra=1:ctu=16"},
		} {
			f.Add(encode(f, ffmpeg, "testsrc2=s=128x96:r=30:d=0.3", options[0], "-x265-params", "log-level=none:pools=1:"+options[1]))
		}
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		codec.Loud = true
		d, _ := New(nil)
		d.(*decoder).Threads(len(stream)%2*3 + 1)
		for i, s := range samples(stream) {
			pictures, _ := d.Decode(s, int64(i), i%5 == 4)
			for _, p := range pictures {
				p.Release()
			}
			if i > 12 {
				break
			}
		}
		d.Flush()
	})
}

// A file with bytes gone wrong still gives a picture for most samples, and never a panic.
func TestDamage(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	stream := encode(t, ffmpeg, "testsrc2=s=192x128:r=30:d=1", "yuv420p", "-x265-params", "log-level=none:pools=1:bframes=3:slices=2:keyint=15:weightb=1")
	whole := samples(stream)
	random := rand.New(rand.NewPCG(1, 2))
	for range 150 {
		d, _ := New(nil)
		count := 0
		for i, s := range whole {
			s = bytes.Clone(s)
			if i > 0 {
				for range random.IntN(4) {
					s[random.IntN(len(s)-8)+8] ^= byte(1 << random.IntN(8))
				}
			}
			pictures, _ := d.Decode(s, int64(i), false)
			count += len(pictures)
			for _, p := range pictures {
				p.Release()
			}
		}
		if count += len(d.Flush()); count < len(whole)/3 {
			t.Errorf("%d pictures of %d samples", count, len(whole))
		}
	}
}
