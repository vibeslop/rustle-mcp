package vp9

import (
	"bytes"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
)

// Whatever is in a stream, decoding it ends, without a panic.
func FuzzDecode(f *testing.F) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		for _, options := range []string{"-b:v 100k", "-b:v 100k -aq-mode 3 -frame-parallel 0", "-twice -b:v 100k -auto-alt-ref 1 -lag-in-frames 10 -frame-parallel 0"} {
			f.Add(encode(f, ffmpeg, "testsrc2=s=128x96:r=30:d=0.4", "yuv420p", strings.Fields(options)...))
		}
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		d, _ := New(nil)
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
	stream := encode(t, ffmpeg, "testsrc2=s=192x128:r=30:d=1", "yuv420p", "-g", "10", "-b:v", "200k")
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
