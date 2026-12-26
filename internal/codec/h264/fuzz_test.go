package h264

import (
	"os/exec"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// Whatever is in a stream, decoding it ends, without a panic.
func FuzzDecode(f *testing.F) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		for _, options := range [][]string{{"-profile:v", "high"}, {"-x264-params", "cabac=0:slices=2"},
			{"-flags", "+ildct+ilme"}, {"-flags", "+ildct+ilme", "-x264-params", "cabac=0:direct=temporal"}, {"-pix_fmt", "yuv422p10le"},
			{"-pix_fmt", "yuv444p", "-qp", "0"}, {"-pix_fmt", "gray", "-preset", "veryslow"}} {
			f.Add(encode(f, ffmpeg, "testsrc2=s=64x64:r=30:d=0.3", options...))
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
			if i > 20 {
				break
			}
		}
		d.Flush()
	})
}
