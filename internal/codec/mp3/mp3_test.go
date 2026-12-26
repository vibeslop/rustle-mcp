package mp3

import (
	"encoding/binary"
	"math"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/container"
)

// A sweep, a beat and some noise, a little different on each side.
const music = "aevalsrc=0.3*sin(t*t*3000)+0.3*sin(2*PI*440*t)*lt(mod(t\\,0.5)\\,0.05)+0.05*random(1)|0.2*sin(t*t*3000)+0.3*sin(2*PI*660*t)+0.05*random(2):s=48000:d=4"

func generate(t testing.TB, args string) []byte {
	if strings.Contains(args, "mp2") {
		args += " -f mp2"
	} else {
		args += " -c:a libmp3lame -write_xing 0 -f mp3"
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	data, err := exec.Command(ffmpeg, append(append([]string{"-v", "error", "-f", "lavfi", "-i", music}, strings.Fields(args)...), "-")...).Output()
	if err != nil {
		t.Skipf("this ffmpeg makes no MP3: %v", err)
	}
	return data
}

func frames(data []byte) (out [][]byte) {
	for i := 0; i+4 < len(data); {
		size, _, _, _ := container.MPEGFrame(data[i:])
		if size == 0 {
			i++
			continue
		}
		out = append(out, data[i:min(len(data), i+size)])
		i += size
	}
	return out
}

func TestMatch(t *testing.T) {
	for _, args := range []string{"-b:a 128k", "-b:a 320k", "-b:a 64k", "-q:a 5", "-ac 1 -b:a 64k", "-ar 44100 -b:a 192k -joint_stereo 0", "-ar 32000 -b:a 96k",
		"-ar 24000 -b:a 64k", "-ar 22050 -ac 1 -b:a 32k", "-ar 16000 -b:a 48k", "-ar 11025 -b:a 24k", "-ar 8000 -ac 1 -b:a 16k",
		"-c:a mp2 -b:a 192k", "-c:a mp2 -b:a 384k", "-c:a mp2 -ac 1 -b:a 48k", "-c:a mp2 -ar 44100 -b:a 128k", "-c:a mp2 -ar 32000 -b:a 64k", "-c:a mp2 -ar 24000 -b:a 64k", "-c:a mp2 -ar 16000 -ac 1 -b:a 32k"} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			data := generate(t, args)
			decoder := "mp3float"
			if strings.Contains(args, "mp2") {
				decoder = "mp2float"
			}
			command := exec.Command("ffmpeg", "-v", "error", "-flags2", "+skip_manual", "-c:a", decoder, "-f", "mp3", "-i", "-", "-f", "f32le", "-")
			command.Stdin = strings.NewReader(string(data))
			want, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			d, _ := New(nil)
			var signal, noise float64
			at := 0
			for i, f := range frames(data) {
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
			if at < len(want)-8*1152 {
				t.Errorf("%d bytes of sound, want %d", at, len(want))
			}
			if db := 10 * math.Log10(signal/(noise+1e-20)); db < 90 {
				t.Errorf("%.1f dB from ffmpeg's", db)
			}
		})
	}
}

func BenchmarkDecode(b *testing.B) {
	parts := frames(generate(b, "-b:a 128k"))
	d, _ := New(nil)
	b.ReportAllocs()
	for b.Loop() {
		for _, f := range parts {
			_, _ = d.Decode(f)
		}
	}
	b.ReportMetric(float64(b.N)*4/b.Elapsed().Seconds(), "times-real-time")
}

func FuzzDecode(f *testing.F) {
	for _, args := range []string{"-b:a 128k", "-ar 22050 -b:a 48k", "-c:a mp2 -b:a 192k"} {
		for _, p := range frames(generate(f, args))[10:14] {
			f.Add(p)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		d, _ := New(nil)
		for range 2 { // The next frame reuses the decoder state.
			_, _ = d.Decode(data)
		}
	})
}
