package media

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// Two tones at another rate are the same tones: the one the new rate can't hold is gone, and
// nothing is added. 48 kHz to 16 is a plain third, so only the odd rates show a filter whose
// parts are out of order.
func TestAnotherRateAddsNothing(t *testing.T) {
	const to = 16000
	for _, from := range []int{8000, 11025, 22050, 32000, 44100, 48000, 96000} {
		f := filterOf(from, to)
		high := 3000.0
		if from > 2*9500 {
			high = 9500
		}
		before := f.taps/2 - 1
		in := make([]float32, from+f.taps+f.down)
		for i := range in {
			at := float64(i-before) / float64(from)
			in[i] = float32(0.4*math.Sin(2*math.Pi*1000*at) + 0.4*math.Sin(2*math.Pi*high*at))
		}
		out := make([]float32, to*9/10)
		f.run(in, out)
		var noise float64
		for i, v := range out {
			at := float64(i) / to
			want := 0.4 * math.Sin(2*math.Pi*1000*at)
			if high < to/2 {
				want += 0.4 * math.Sin(2*math.Pi*high*at)
			}
			noise += (float64(v) - want) * (float64(v) - want)
		}
		if db := 10 * math.Log10(noise/float64(len(out))/0.08); db > -60 {
			t.Errorf("%d Hz to %d: what is added is %.0f dB below a tone", from, to, -db)
		}
	}
}

// Long sound is decoded in pieces, which must meet without a seam.
func TestLongSoundHasNoSeams(t *testing.T) {
	const from, seconds = 11025, 2*decodeSeconds + 7
	tone := func(at float64) float64 { return 0.5 * math.Sin(2*math.Pi*440*at) }
	data := make([]byte, 44, 44+2*from*seconds)
	copy(data, "RIFF....WAVEfmt ")
	put := binary.LittleEndian
	put.PutUint32(data[4:], uint32(36+2*from*seconds))
	put.PutUint32(data[16:], 16)
	put.PutUint16(data[20:], 1)
	put.PutUint16(data[22:], 1)
	put.PutUint32(data[24:], from)
	put.PutUint32(data[28:], 2*from)
	put.PutUint16(data[32:], 2)
	put.PutUint16(data[34:], 16)
	copy(data[36:], "data")
	put.PutUint32(data[40:], uint32(2*from*seconds))
	for i := range from * seconds {
		data = put.AppendUint16(data, uint16(int16(math.Round(32767*tone(float64(i)/from)))))
	}
	path := filepath.Join(t.TempDir(), "long.wav")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	const start, rate = 2, 16000
	pcm, err := DecodePCM(context.Background(), path, start, seconds, settings(t), PCMOptions{Rate: rate})
	if err != nil {
		t.Fatal(err)
	}
	got := pcm.Channels[0]
	if want := (seconds - start) * rate; len(got) != want {
		t.Fatalf("%d samples, want %d", len(got), want)
	}
	for i, v := range got[:len(got)-rate/10] {
		if want := tone(start + float64(i)/rate); math.Abs(float64(v)-want) > 0.002 {
			t.Fatalf("at %.4f s: %.4f, want %.4f", start+float64(i)/rate, v, want)
		}
	}
}
