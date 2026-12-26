package opus

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/container"
)

// A sweep, a beat and some noise, a little different on each side; and something like a
// voice, a buzz whose pitch and vowel move, with pauses.
const (
	song   = "aevalsrc=0.3*sin(t*t*3000)+0.3*sin(2*PI*440*t)*lt(mod(t\\,0.5)\\,0.05)+0.05*random(1)|0.2*sin(t*t*3000)+0.3*sin(2*PI*660*t)+0.05*random(2):s=48000:d=4"
	voice1 = "aevalsrc=0.6*(mod(t*(120+30*sin(3*t))\\,1)-0.5)*gt(mod(t\\,1.3)\\,0.3)*(0.6+0.4*sin(9*t))+0.01*random(1):s=48000:d=5,equalizer=f=700:width_type=q:w=3:g=15,equalizer=f=1900:width_type=q:w=4:g=12"
)

func packets(t testing.TB, sound, args string) (string, *container.Track, [][]byte) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	path := filepath.Join(t.TempDir(), "x.ogg")
	command := append([]string{"-v", "error", "-f", "lavfi", "-i", sound, "-c:a", "libopus"}, strings.Fields(args)...)
	if out, err := exec.Command(ffmpeg, append(command, path)...).CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg makes no Opus: %s", out)
	}
	disk, err := container.NewDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := container.Open(context.Background(), disk)
	if err != nil {
		t.Fatal(err)
	}
	samples, err := f.Span(context.Background(), f.Tracks[0], -1<<40, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Load(context.Background(), f.Tracks[0], samples)
	if err != nil {
		t.Fatal(err)
	}
	return path, f.Tracks[0], out
}

func TestMatch(t *testing.T) {
	// ffmpeg rounds to 16 bits, which is where the limits for music and speech come from. In
	// the others the encoder switches between the two, and this decoder skips the reference's
	// cross-fade with sound made up for the purpose.
	for _, c := range []struct {
		name, sound, args string
		least             float64
	}{
		{"music", song, "-b:a 128k", 85},
		{"rich", song, "-b:a 450k", 85},
		{"poor", song, "-b:a 32k", 85},
		{"short", song, "-b:a 96k -frame_duration 2.5", 85},
		{"5ms", song, "-b:a 96k -frame_duration 5", 85},
		{"10ms", song, "-b:a 64k -frame_duration 10 -ac 1", 85},
		{"long", song, "-b:a 96k -frame_duration 60", 85},
		{"voice", voice1, "-b:a 24k -application voip", 40},
		{"narrow", voice1, "-b:a 8k -application voip", 40},
		{"medium", voice1, "-b:a 10k -application voip -ar 12000", 40},
		{"wide", voice1, "-b:a 16k -application voip -ar 16000", 40},
		{"60ms", voice1, "-b:a 16k -application voip -frame_duration 60", 40},
		{"10ms voice", voice1, "-b:a 16k -application voip -frame_duration 10", 40},
		{"stereo voice", song, "-b:a 24k -application voip", 40},
		{"both", voice1, "-b:a 32k -application voip", 40},
		{"both 10ms", voice1, "-b:a 40k -application voip -frame_duration 10", 40},
		{"both stereo", song, "-b:a 40k -application voip", 40},
		{"surround", song, "-af pan=5.1|c0=c0|c1=c1|c2=c0|c3=c1|c4=c0|c5=c1 -b:a 256k", 85},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path, track, frames := packets(t, c.sound, c.args)
			raw, err := exec.Command("ffmpeg", "-v", "error", "-flags2", "+skip_manual", "-c:a", "libopus", "-i", path, "-f", "f32le", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			d, err := New(track.Config)
			if err != nil {
				t.Fatal(err)
			}
			modes := map[int]int{}
			var signal, noise float64
			at := 0
			// ffmpeg puts 5.1 in another order.
			place := []int{0, 1, 2, 3, 4, 5}
			if d.Channels() == 6 {
				place = []int{0, 2, 1, 5, 3, 4}
			}
			for i, f := range frames {
				modes[int(f[0]>>3)]++
				out, err := d.Decode(f)
				if err != nil {
					t.Fatalf("packet %d: %v", i, err)
				}
				var s, e float64
				for k := range out[0] {
					for c := range out {
						ch := out[place[c]]
						if at+4 > len(raw) {
							break
						}
						w := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[at:])))
						at += 4
						s += w * w
						e += (w - float64(ch[k])) * (w - float64(ch[k]))
					}
				}
				signal, noise = signal+s, noise+e
			}
			db := 10 * math.Log10(signal/(noise+1e-20))
			t.Logf("%.1f dB, modes %v, %d of %d bytes", db, modes, at, len(raw))
			if at < len(raw)-4*len(d.(*decoder).out)*2880 {
				t.Errorf("%d bytes of sound, want %d", at, len(raw))
			}
			if db < c.least {
				t.Errorf("%.1f dB from the reference", db)
			}
		})
	}
}

func BenchmarkDecode(b *testing.B) {
	for _, c := range [][3]string{{"music", song, "-b:a 128k"}, {"voice", voice1, "-b:a 20k -application voip"}} {
		b.Run(c[0], func(b *testing.B) {
			_, track, frames := packets(b, c[1], c[2])
			d, _ := New(track.Config)
			b.ReportAllocs()
			b.ResetTimer()
			n := 0
			for b.Loop() {
				for _, f := range frames {
					d.Decode(f)
				}
				n += len(frames)
			}
			b.ReportMetric(float64(n)*0.02/b.Elapsed().Seconds(), "x")
		})
	}
}

func FuzzDecode(f *testing.F) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 64 {
		b := make([]byte, 1+r.IntN(200))
		for j := range b {
			b[j] = byte(r.Uint32())
		}
		b[0] = byte(i << 2)
		f.Add(b, b)
	}
	f.Fuzz(func(t *testing.T, a, b []byte) {
		d, _ := New(nil)
		d.Decode(a)
		d.Decode(b)
		out, _ := d.Decode(a)
		if len(out) != 2 || len(out[0]) == 0 || len(out[0]) > 5760 {
			t.Fatal("wrong length")
		}
	})
}
