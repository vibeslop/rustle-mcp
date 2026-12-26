package hearing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestMedianUsesOriginalNeighbours(t *testing.T) {
	x := []float32{8, 1, 7, 2, 6, 3, 5}
	median(x)
	if !slices.Equal(x, []float32{1, 7, 2, 6, 3, 5, 3}) {
		t.Fatal(x)
	}
}

func TestSpectrogramEdges(t *testing.T) {
	pcm := make([]float32, 9*hop)
	for i := range pcm {
		pcm[i] = .25
	}
	for _, f := range []*front{frontEnd(), fineFront()} {
		// The reflected first and last windows see the same constant
		// signal as a full interior window, including pre-emphasis.
		db := f.spectrogram(pcm, -1, 10)
		row := func(i int) []float32 { return db[(i+1)*f.bands:][:f.bands] }
		for i := range 9 {
			if !slices.Equal(row(i), row(4)) {
				t.Fatalf("%d bands: frame %d differs across the reflection", f.bands, i)
			}
		}
		if !slices.Equal(row(-1), row(9)) || slices.Equal(row(0), row(-1)) {
			t.Fatalf("%d bands: invalid padding", f.bands)
		}
	}
}

func tone(hz float64, seconds, gain float64) []float32 {
	pcm := make([]float32, int(seconds*Rate))
	for i := range pcm {
		pcm[i] = float32(gain * math.Sin(2*math.Pi*hz*float64(i)/Rate))
	}
	return pcm
}

func near(t *testing.T, what string, got, want, by float64) {
	t.Helper()
	if math.Abs(got-want) > by {
		t.Errorf("%s is %.4f, want %.4f ± %.4f", what, got, want, by)
	}
}

// The expected values are the published model's, run by the authors' own PyTorch code on
// the same samples, its spectrogram included. Eight-bit weights move single scores by up
// to 0.15, on average by 0.0003.
func TestFineScoresMatchThePublishedModel(t *testing.T) {
	sweep, beeps := make([]float32, 10*Rate), tone(1000, 10, 0.3)
	for i := range sweep {
		at := float64(i) / Rate
		sweep[i] = float32(0.3 * math.Sin(2*math.Pi*(100*at+350*at*at)))
		if math.Mod(at, 0.5) >= 0.25 {
			beeps[i] = 0
		}
	}
	labels := strings.Split(strings.TrimSpace(fineLabelFile), "\n")
	for _, c := range []struct {
		name string
		pcm  []float32
		step int
		want map[string]float64
	}{
		{"tone", tone(440, 10, 0.3), 125, map[string]float64{"Sine wave": 0.737, "Busy signal": 0.028, "Music": 0.020, "Speech": 0}},
		{"sweep", sweep, 30, map[string]float64{"Chirp tone": 0.608, "Sine wave": 0.269, "Sound effect": 0.205}},
		{"beeps", beeps, 125, map[string]float64{"Beep": 0.296, "Sine wave": 0.038}},
	} {
		steps := fineLoaded().scores(fineFront().spectrogram(c.pcm, 0, fineFrames), newFineSpace())
		if len(steps) != fineSteps {
			t.Fatalf("%d steps, want %d", len(steps), fineSteps)
		}
		for label, want := range c.want {
			near(t, c.name+": "+label, float64(steps[c.step][slices.Index(labels, label)]), want, 0.05)
		}
	}
}

// The assembly and Go versions must agree, whichever this machine runs.
func TestConvolutionKernels(t *testing.T) {
	const count, taps = 3, 5
	random := func(n int) []float32 {
		v := make([]float32, n)
		for i := range v {
			v[i] = 10 * (rand.Float32() - 0.5)
		}
		return v
	}
	x, weights, offsets := random(count*kernelCols*(taps+2)), random(count*kernelCols*taps), []int{0, 48, 96, 144, 240}
	by := weights[:count*kernelCols]
	for name, pair := range map[string][2]func(y []float32){
		"depthwise fallback": {
			func(y []float32) { depthwiseAny(count, taps, &offsets[0], &x[0], &weights[0], &y[0]) },
			func(y []float32) { depthwiseGo(count, taps, offsets, x, weights, y) },
		},
		"depthwise": {
			func(y []float32) { depthwise(count, taps, &offsets[0], &x[0], &weights[0], &y[0]) },
			func(y []float32) { depthwiseGo(count, taps, offsets, x, weights, y) },
		},
		"relu":  {func(y []float32) { relu(count, &y[0], &by[0]) }, func(y []float32) { reluGo(y, by) }},
		"swish": {func(y []float32) { swish(count, &y[0], &by[0]) }, func(y []float32) { swishGo(y, by) }},
		"add":   {func(y []float32) { add(count, &y[0], &by[0]) }, func(y []float32) { addGo(y, by) }},
	} {
		fast := random(count*kernelCols + 1)
		plain := slices.Clone(fast)
		pair[0](fast)
		pair[1](plain)
		for i := range plain {
			near(t, name, float64(fast[i]), float64(plain[i]), 1e-4)
		}
	}
}

func TestWeightsAreTheOnesDescribed(t *testing.T) {
	sums, err := os.ReadFile("weights/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string][]byte{
		"master.bin": weightFile, "kinds.bin": kindFile, "fmn10.bin": fineFile,
		"letters.bin": letterWeights, "voices.bin": voiceWeights,
		"bars.txt": []byte(barList), "master-names.txt": []byte(nameList),
		"labels.txt": []byte(labelFile), "fine-labels.txt": []byte(fineLabelFile), "sounds.txt": []byte(soundFile),
	} {
		sum := sha256.Sum256(file)
		if !strings.Contains(string(sums), hex.EncodeToString(sum[:])+"  "+name+"\n") {
			t.Errorf("SHA-256 mismatch for %s: %x", name, sum)
		}
	}
}

func TestMultiplyMatchesTheDefinition(t *testing.T) {
	random := func(n int) []float32 {
		v := make([]float32, n)
		for i := range v {
			v[i] = rand.Float32() - 0.5
		}
		return v
	}
	for _, size := range [][3]int{{1, 1, 1}, {4, 7, 16}, {5, 3, 17}, {8, 64, 32}, {11, 33, 47}, {31, 83, 87}, {32, 96, 128}} {
		m, k, n := size[0], size[1], size[2]
		a, b := random(m*(k+2)), random(k*(n+3))
		turned := make([]float32, n*k)
		for i := range k {
			for j := range n {
				turned[j*k+i] = b[i*(n+3)+j]
			}
		}
		var plain, transposed packed
		plain.pack(b, n+3, k, n)
		transposed.packTransposed(turned, k, k, n)
		if !slices.Equal(plain.data, transposed.data) {
			t.Fatalf("%v: the two ways to pack disagree", size)
		}
		dst := make([]float32, m*(n+1))
		for i := range dst {
			dst[i] = 9
		}
		multiply(dst, n+1, a, k+2, m, &plain, nil)
		for i := range m {
			for j := range n {
				want := 0.0
				for x := range k {
					want += float64(a[i*(k+2)+x]) * float64(b[x*(n+3)+j])
				}
				near(t, "product", float64(dst[i*(n+1)+j]), want, 1e-4)
			}
			if dst[i*(n+1)+n] != 9 {
				t.Fatalf("%v: wrote past row %d", size, i)
			}
		}
	}
	// The assembly and Go kernels must agree, whichever this machine runs.
	a, b := random(kernelRows*192), random(kernelCols*192)
	fast, plain := make([]float32, 3*20+kernelCols), make([]float32, 3*20+kernelCols)
	kernel(192, &a[0], &b[0], &fast[0], 20)
	kernelGo(192, a, b, plain, 20)
	for i := range plain {
		near(t, "kernel", float64(fast[i]), float64(plain[i]), 1e-4)
	}
}

func TestLargeProductsUnderLoad(t *testing.T) {
	if largeProduct == nil {
		t.Skip("no matrix unit")
	}
	// A scheduling interrupt in the middle of a product used to change
	// just a few cells. Compare every output and all padding, bit for bit.
	var wg sync.WaitGroup
	for id := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(id), 1025))
			random := func(n int) []float32 {
				x := make([]float32, n)
				for i := range x {
					x[i] = rng.Float32() - .5
				}
				return x
			}
			var scratch []float32
			for _, size := range [][3]int{{248, 256, 256}, {79, 171, 89}, {64, 96, 98}, {85, 256, 49}, {46, 512, 65}} {
				m, k, n := size[0], size[1], size[2]
				var p packed
				p.pack(random(k*n), n, k, n)
				a, want := random(m*(k+3)), random(m*(n+5))
				got := slices.Clone(want)
				scratch = multiplySmall(want, n+5, a, k+3, m, &p, scratch)
				for range 24 {
					scratch = multiply(got, n+5, a, k+3, m, &p, scratch)
					if !slices.Equal(got, want) {
						t.Errorf("matrix product differs for %v", size)
						return
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestPowerIsTheFourierTransform(t *testing.T) {
	var samples [fftSize]float64
	for i := range samples {
		samples[i] = rand.Float64() - 0.5
	}
	var got [fftSize/2 + 1]float64
	power(&samples, &got)
	for _, k := range []int{0, 1, 77, 255, 256} {
		var sum complex128
		for i, v := range samples {
			sum += complex(v, 0) * cmplx.Rect(1, -2*math.Pi*float64(k*i)/fftSize)
		}
		near(t, "power", got[k], real(sum)*real(sum)+imag(sum)*imag(sum), 1e-8)
	}
}

func TestApproximations(t *testing.T) {
	for x := -90.0; x <= 0; x += 0.013 {
		want := math.Exp(x)
		near(t, "exp", float64(exp(float32(x))), want, want*1e-5+1e-37)
	}
	for x := -12.0; x <= 12; x += 0.0137 {
		v := []float32{float32(x)}
		gelu(v)
		near(t, "gelu", float64(v[0]), x*0.5*math.Erfc(-x/math.Sqrt2), 1e-5)
	}
}

func TestMeasurements(t *testing.T) {
	pcm := slices.Concat(tone(300, 4, 0.02), tone(300, 4, 0.3), make([]float32, 2*Rate), tone(300, 1, 0.3))
	r, err := Listen(context.Background(), pcm, Options{Offset: 60})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Silences) != 1 || len(r.Steps) != 1 || len(r.Hits) != 2 {
		t.Fatalf("silences %v, steps %v, hits %v", r.Silences, r.Steps, r.Hits)
	}
	near(t, "silence start", r.Silences[0].Start, 68, 0.02)
	near(t, "silence end", r.Silences[0].End, 70, 0.02)
	near(t, "step", r.Steps[0].At, 64, 0.02)
	near(t, "step size", r.Steps[0].size(), 23.5, 0.5)
	near(t, "first hit", r.Hits[0].At, 64, 0.02)
	near(t, "second hit", r.Hits[1].At, 70, 0.02)
	near(t, "end", r.End, 71, 1e-9)
	near(t, "level of a sine", average(levels(tone(300, 1, 1))), -3.01, 0.05)
}

func TestTextIsShort(t *testing.T) {
	r := &Report{Peak: -10, Events: []Event{
		{Start: 12.38, End: 12.9, Sound: "dog barking", Likely: true},
		{Start: 14, End: 31.2, Sound: "music", Details: []string{"piano"}, Likely: true},
		{Start: 14.1, End: 31, Sound: "singing", Likely: true},
		{Start: 33.1, End: 33.6, Sound: "glass breaking"},
	}, Dropped: 2, Silences: []Span{{40, 44}}, Steps: []Step{{51, -40, -28}}, Hits: []Hit{{12.4, 30}, {20, 18}, {47.26, 25}}}
	want := "[0:12.4 dog barking] [0:14-0:31 music: piano, singing] [0:33.1 glass breaking?] (2 fainter guesses left out)\n" +
		"silent 0:40-0:44; 12 dB louder from 0:51; sudden sounds at 0:47.3"
	if got := r.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestListen(t *testing.T) {
	ctx := context.Background()
	r, err := Listen(ctx, slices.Concat(make([]float32, 5*Rate), tone(440, 6, 0.3), make([]float32, 5*Rate)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events) == 0 || r.Events[0].Sound != "tone" || !r.Events[0].Likely {
		t.Fatalf("a tone is heard as %q", r)
	}
	near(t, "start", r.Events[0].Start, 5, 0.05)
	near(t, "end", r.Events[0].End, 11, 0.35)

	if r, _ := Listen(ctx, make([]float32, 30*Rate), Options{}); r.String() != "silent throughout" {
		t.Errorf("silence is heard as %q", r)
	}
	broken := tone(440, 3, 0.3)
	broken[100], broken[30000] = float32(math.NaN()), float32(math.Inf(1))
	for name, pcm := range map[string][]float32{"nothing": nil, "one sample": {0.5}, "10 ms": tone(440, 0.01, 0.5), "0.3 s": tone(440, 0.3, 0.5), "not numbers": broken} {
		if r, err := Listen(ctx, pcm, Options{}); err != nil || math.IsNaN(r.Peak) {
			t.Errorf("%s: %v %v", name, r, err)
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Listen(stopped, tone(440, 30, 0.3), Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("after a cancellation: %v", err)
	}
}

func TestConcurrentCallsAgree(t *testing.T) {
	pcm := tone(440, 12, 0.3)
	want, _ := Listen(context.Background(), pcm, Options{Workers: 1})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if got, err := Listen(context.Background(), pcm, Options{Workers: 3}); err != nil || got.String() != want.String() {
				t.Errorf("got %v (%v), want %v", got, err, want)
			}
		})
	}
	wg.Wait()
}

func BenchmarkListenTwoMinutes(b *testing.B) {
	pcm := make([]float32, 120*Rate)
	for i := range pcm {
		pcm[i] = rand.Float32() - 0.5
	}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = Listen(context.Background(), pcm, Options{})
	}
}

func BenchmarkLoad(b *testing.B) {
	for b.Loop() {
		unpack(weightFile)
	}
}
