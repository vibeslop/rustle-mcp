package aac

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"testing"
)

const mixture = "aevalsrc='0.3*sin(2*PI*(200+900*t)*t)+0.2*sin(2*PI*3000*t)*lt(mod(t,0.5),0.02)|0.3*sin(2*PI*440*t)+0.1*(random(0)-0.5)':s=%d:d=3"

func TestAgainstFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	for i, c := range []struct {
		rate    int
		options string
		exact   bool // no made-up noise
	}{
		{44100, "-c:a aac -b:a 128k -aac_pns 0", true},
		{44100, "-c:a aac -b:a 64k -aac_pns 0 -aac_is 0", true},
		{48000, "-c:a aac -b:a 192k -aac_pns 0", true},
		{48000, "-c:a aac -b:a 48k -aac_pns 0", true},
		{22050, "-c:a aac -b:a 64k -aac_pns 0", true},
		{16000, "-c:a aac -b:a 48k -aac_pns 0 -ac 1", true},
		{96000, "-c:a aac -b:a 256k -aac_pns 0", true},
		{64000, "-c:a aac -b:a 200k -aac_pns 0", true},
		{32000, "-c:a aac -b:a 96k -aac_pns 0", true},
		{8000, "-c:a aac -b:a 24k -aac_pns 0 -ac 1", true},
		{44100, "-c:a aac_at -b:a 128k", true},
		{48000, "-c:a aac_at -b:a 96k -ac 1", true},
		{44100, "-c:a aac -b:a 64k", false},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			args := append([]string{"-v", "error", "-f", "lavfi", "-i", fmt.Sprintf(mixture, c.rate)}, strings.Fields(c.options)...)
			stream, err := exec.Command(ffmpeg, append(args, "-f", "adts", "-")...).Output()
			if err != nil {
				t.Skip(c.options, err)
			}
			command := exec.Command(ffmpeg, "-v", "error", "-f", "aac", "-i", "-", "-f", "f32le", "-")
			command.Stdin = bytes.NewReader(stream)
			raw, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			config, packets := ADTS(stream)
			d, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			var got []float32
			for k, p := range packets {
				out, err := d.Decode(p)
				if err != nil {
					t.Fatalf("packet %d: %v", k, err)
				}
				for i := range out[0] {
					for ch := range out {
						got = append(got, out[ch][i])
					}
				}
			}
			if d := len(got) - len(raw)/4; d < 0 || d > 8192 {
				t.Fatalf("%d samples, ffmpeg %d", len(got), len(raw)/4)
			}
			signal, wrong := 0.0, 0.0
			for i := range len(raw) / 4 {
				want := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:])))
				signal += want * want
				wrong += (float64(got[i]) - want) * (float64(got[i]) - want)
			}
			if db := 10 * math.Log10(signal/(wrong+1e-30)); c.exact && db < 90 || db < 12 {
				t.Errorf("%d Hz %s: %.1f dB", c.rate, c.options, db)
			} else {
				t.Logf("%.0f dB, %d packets", db, len(packets))
			}
		})
	}
}
