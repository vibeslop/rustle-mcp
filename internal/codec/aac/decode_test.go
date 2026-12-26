package aac

import (
	"fmt"
	"os/exec"
	"testing"
)

func adts(t testing.TB, rate int, options ...string) []byte {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", fmt.Sprintf(mixture, rate)}, options...)
	stream, err := exec.Command(ffmpeg, append(args, "-f", "adts", "-")...).Output()
	if err != nil {
		t.Skip(err)
	}
	return stream
}

func BenchmarkDecode(b *testing.B) {
	config, packets := ADTS(adts(b, 44100, "-c:a", "aac", "-b:a", "128k"))
	d, err := New(config)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		for _, p := range packets {
			if _, err := d.Decode(p); err != nil {
				b.Fatal(err)
			}
			n++
		}
	}
	b.ReportMetric(float64(n)*1024/44100/b.Elapsed().Seconds(), "x-realtime")
}

// Whatever is in a packet, decoding it ends, without a panic.
func FuzzDecode(f *testing.F) {
	for _, options := range [][]string{{"-c:a", "aac", "-b:a", "64k"}, {"-c:a", "aac", "-b:a", "256k"}} {
		config, packets := ADTS(adts(f, 44100, options...))
		for _, p := range packets[:8] {
			f.Add(config, p)
		}
	}
	f.Fuzz(func(t *testing.T, config, packet []byte) {
		if d, err := New(config); err == nil {
			_, _ = d.Decode(packet)
			_, _ = d.Decode(packet)
		}
	})
}
