package vorbis_test

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/vorbis"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
)

const song = "aevalsrc=0.3*sin(t*t*3000)+0.3*sin(2*PI*440*t)*lt(mod(t\\,0.5)\\,0.05)+0.05*random(1)|0.2*sin(t*t*3000)+0.3*sin(2*PI*660*t)+0.05*random(2):s=48000:d=4"

func packets(t testing.TB, path string) (*container.Track, [][]byte) {
	disk, err := container.NewDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := container.Open(context.Background(), disk)
	if err != nil {
		t.Fatal(err)
	}
	track := f.First(container.Audio)
	samples, err := f.Span(context.Background(), track, -1<<40, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Load(context.Background(), track, samples)
	if err != nil {
		t.Fatal(err)
	}
	return track, out
}

func generate(t testing.TB, args string) string {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	path := filepath.Join(t.TempDir(), "x.ogg")
	command := append([]string{"-v", "error", "-f", "lavfi", "-i", song, "-c:a", "vorbis", "-strict", "-2"}, strings.Fields(args)...)
	if out, err := exec.Command(ffmpeg, append(command, path)...).CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg makes no Vorbis: %s", out)
	}
	return path
}

func match(t *testing.T, path string) {
	track, frames := packets(t, path)
	// ffmpeg's assembly gets the side of a channel pair wrong where the middle is zero; its C
	// code follows the specification.
	raw, err := exec.Command("ffmpeg", "-cpuflags", "0", "-v", "error", "-flags2", "+skip_manual", "-i", path, "-map", "0:a:0", "-f", "f32le", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	d, err := vorbis.New(track.Config)
	if err != nil {
		t.Fatal(err)
	}
	var signal, noise float64
	// ffmpeg also gives the first block, which has nothing to overlap with yet.
	probe, _ := vorbis.Lengths(track.Config)
	probe(frames[0])
	at := int(probe(frames[0])) * 4 * track.Channels
	length, _ := vorbis.Lengths(track.Config)
	for i, f := range frames {
		out, err := d.Decode(f)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		if n := length(f); n != int64(len(out[0])) {
			t.Fatalf("packet %d gives %d samples, not %d", i, len(out[0]), n)
		}
		for k := range out[0] {
			for _, ch := range out {
				if at+4 > len(raw) {
					break
				}
				w := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[at:])))
				at += 4
				signal += w * w
				noise += (w - float64(ch[k])) * (w - float64(ch[k]))
			}
		}
	}
	db := 10 * math.Log10(signal/(noise+1e-20))
	t.Logf("%.1f dB over %d of %d bytes", db, at, len(raw))
	if db < 90 || at < len(raw)-8*8192 {
		t.Errorf("%.1f dB from ffmpeg's over %d of %d bytes", db, at, len(raw))
	}
}

func TestMatch(t *testing.T) {
	for _, args := range []string{"-b:a 128k -ac 2", "-ar 44100 -ac 2 -q:a 8", "-ar 22050 -ac 2 -b:a 48k"} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			match(t, generate(t, args))
		})
	}
	// Files of other encoders, named by hand: they are other people's recordings.
	for _, path := range filepath.SplitList(os.Getenv("VORBIS")) {
		t.Run(filepath.Base(path), func(t *testing.T) { match(t, path) })
	}
}

func BenchmarkDecode(b *testing.B) {
	track, frames := packets(b, generate(b, "-b:a 128k -ac 2"))
	d, err := vorbis.New(track.Config)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		for _, f := range frames {
			out, _ := d.Decode(f)
			n += len(out[0])
		}
	}
	b.ReportMetric(float64(n)/48000/b.Elapsed().Seconds(), "x")
}

func FuzzDecode(f *testing.F) {
	track, frames := packets(f, generate(f, "-b:a 128k -ac 2"))
	f.Add(track.Config, frames[3])
	r := rand.New(rand.NewPCG(3, 4))
	for range 200 {
		c, p := append([]byte(nil), track.Config...), append([]byte(nil), frames[r.IntN(len(frames))]...)
		if r.IntN(2) == 0 {
			c[r.IntN(len(c))] ^= byte(1 << r.IntN(8))
		}
		for range 3 {
			p[r.IntN(len(p))] = byte(r.Uint32())
		}
		f.Add(c, p)
	}
	f.Fuzz(func(t *testing.T, config, packet []byte) {
		d, err := vorbis.New(config)
		if err != nil {
			return
		}
		d.Decode(packet)
		d.Decode(frames[4])
		d.Decode(packet)
	})
}
