package ac3

import (
	"encoding/binary"
	"math"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// A sweep, a beat and some noise, a little different on each side.
const music = "aevalsrc=0.3*sin(t*t*3000)+0.3*sin(2*PI*440*t)*lt(mod(t\\,0.5)\\,0.05)+0.05*random(1)|0.2*sin(t*t*3000)+0.3*sin(2*PI*660*t)+0.05*random(2):s=48000:d=4"

func generate(t testing.TB, args string) []byte {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	data, err := exec.Command(ffmpeg, append(append([]string{"-v", "error", "-f", "lavfi", "-i", music}, strings.Fields(args)...), "-")...).Output()
	if err != nil {
		t.Skipf("this ffmpeg can't: %v", err)
	}
	return data
}

func frames(data []byte) (out [][]byte) {
	for len(data) > 0 {
		h, ok := Parse(data)
		if !ok {
			data = data[1:]
			continue
		}
		n := min(len(data), h.Size)
		out = append(out, data[:n])
		data = data[n:]
	}
	return out
}

// distance is how much stronger the sound is than its difference from ffmpeg's.
func distance(t testing.TB, data []byte) float64 {
	command := exec.Command("ffmpeg", "-v", "error", "-c:a", "ac3", "-f", "ac3", "-i", "-", "-f", "f32le", "-")
	if h, _ := Parse(data); h.plus {
		command.Args[4], command.Args[6] = "eac3", "eac3"
	}
	command.Stdin = strings.NewReader(string(data))
	want, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	d, _ := New(nil)
	var signal, noise float64
	at := 0
	for i, f := range frames(data) {
		if h, _ := Parse(f); h.Extra || len(f) < h.Size {
			continue
		}
		out, err := d.Decode(f)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		for k := range out[0] {
			for _, c := range out {
				if at+4 > len(want) {
					break
				}
				w := float64(math.Float32frombits(binary.LittleEndian.Uint32(want[at:])))
				at += 4
				signal += w * w
				noise += (w - float64(c[k])) * (w - float64(c[k]))
			}
		}
	}
	if at < len(want)*9/10 {
		t.Errorf("%d bytes of sound, want %d", at, len(want))
	}
	return 10 * math.Log10(signal/(noise+1e-20))
}

func TestMatch(t *testing.T) {
	for _, args := range []string{"-c:a ac3 -b:a 192k -f ac3", "-c:a ac3 -b:a 640k -f ac3", "-c:a ac3 -b:a 96k -f ac3", "-ac 1 -c:a ac3 -b:a 96k -f ac3", "-ac 6 -c:a ac3 -b:a 448k -f ac3",
		"-ar 44100 -c:a ac3 -b:a 192k -f ac3", "-ar 32000 -c:a ac3 -b:a 128k -f ac3",
		"-c:a eac3 -b:a 192k -f eac3", "-c:a eac3 -b:a 640k -f eac3", "-ac 6 -c:a eac3 -b:a 384k -f eac3", "-ac 1 -c:a eac3 -b:a 64k -f eac3"} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			// What is left is the noise that decoders make up where the encoder spent no bits.
			db := distance(t, generate(t, args))
			if t.Logf("%.1f dB", db); db < 25 {
				t.Errorf("%.1f dB from ffmpeg's", db)
			}
		})
	}
}

func FuzzDecode(f *testing.F) {
	for _, args := range []string{"-c:a ac3 -b:a 192k -f ac3", "-ac 6 -c:a eac3 -b:a 384k -f eac3"} {
		for _, p := range frames(generate(f, args))[10:14] {
			f.Add(p)
		}
	}
	codec.Loud = true
	f.Fuzz(func(t *testing.T, data []byte) {
		d, _ := New(nil)
		_, _ = d.Decode(data)
		_, _ = d.Decode(data)
	})
}
