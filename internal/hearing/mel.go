package hearing

import (
	"math"
	"math/cmplx"
	"sync"
)

const (
	Rate     = 16000
	hop      = 160
	fftSize  = 512
	melBands = 64
)

// front makes one model's spectrogram: a row of mel bands every hop samples (10 ms).
type front struct {
	bands  int
	window [fftSize]float64
	// emphasis is how much of each sample is taken from the next, which evens out the
	// spectrum's fall towards high frequencies.
	emphasis float64
	// filters are the mel bands' triangles: each starts at a bin and weighs a run of them.
	filters []filter
	// scale turns a band's power into the number the model reads.
	scale func(power float64) float32
}

type filter struct {
	first   int
	weights []float64
}

// CED was trained on 64 bands from 0 to 8000 Hz, a 512-sample Hann window, in decibels.
var frontEnd = sync.OnceValue(func() *front {
	f := &front{bands: melBands, scale: func(p float64) float32 { return float32(10 * math.Log10(max(p, 1e-10))) }}
	for i := range f.window {
		f.window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/fftSize)
	}
	// The HTK mel scale, whose bands' edges are evenly spaced.
	top := 2595 * math.Log10(1+Rate/2/700.0)
	edge := func(i int) float64 { return 700 * (math.Pow(10, top*float64(i)/(melBands+1)/2595) - 1) }
	for b := range melBands {
		low, centre, high := edge(b), edge(b+1), edge(b+2)
		f.filters = append(f.filters, triangle(func(hz float64) float64 { return min((hz-low)/(centre-low), (high-hz)/(high-centre)) }))
	}
	return f
})

// The frame-level model was trained on 128 bands from 0 to 7000 Hz, a 400-sample Hann
// window, in natural logarithms. Its triangles are straight on the mel scale, not in hertz.
var fineFront = sync.OnceValue(func() *front {
	f := &front{bands: fineBands, emphasis: 0.97, scale: func(p float64) float32 { return float32((math.Log(max(p, 1e-7)) + 4.5) / 5) }}
	const width = 400
	for i := range width {
		f.window[(fftSize-width)/2+i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/(width-1))
	}
	mel := func(hz float64) float64 { return 1127 * math.Log(1+hz/700) }
	step := mel(7000) / (fineBands + 1)
	for b := range fineBands {
		f.filters = append(f.filters, triangle(func(hz float64) float64 {
			at := mel(hz)/step - float64(b)
			return min(at, 2-at)
		}))
	}
	return f
})

// triangle keeps the bins where weight is positive.
func triangle(weight func(hz float64) float64) filter {
	var f filter
	for bin := range fftSize/2 + 1 {
		if w := weight(float64(bin) * Rate / fftSize); w > 0 {
			if f.weights == nil {
				f.first = bin
			}
			f.weights = append(f.weights, w)
		}
	}
	return f
}

// circle holds the Fourier transform's constants.
var circle = sync.OnceValue(func() *struct {
	// twiddle is e^(-2πi k/fftSize) for the first half circle.
	twiddle [fftSize / 2]complex128
	reverse [fftSize / 2]int
} {
	f := new(struct {
		twiddle [fftSize / 2]complex128
		reverse [fftSize / 2]int
	})
	for i := range f.twiddle {
		f.twiddle[i] = cmplx.Rect(1, -2*math.Pi*float64(i)/fftSize)
	}
	for i := range f.reverse {
		for bit := 1; bit < fftSize/2; bit <<= 1 {
			f.reverse[i] <<= 1
			if i&bit != 0 {
				f.reverse[i] |= 1
			}
		}
	}
	return f
})

// power sets spectrum to the power in each frequency bin of 512 windowed samples, by a
// 256-point complex FFT of the even and odd samples as real and imaginary parts.
func power(samples *[fftSize]float64, spectrum *[fftSize/2 + 1]float64) {
	f := circle()
	const half = fftSize / 2
	var z [half]complex128
	// Consecutive pairs in bit-reversed order come from opposite halves
	// of the input. Do the size-two butterflies while loading them.
	for r := 0; r < half; r += 2 {
		i := 2 * f.reverse[r]
		a := complex(samples[i], samples[i+1])
		b := complex(samples[i+half], samples[i+half+1])
		z[r], z[r+1] = a+b, a-b
	}
	for size := 4; size <= half; size *= 2 {
		step := fftSize / size
		for start := 0; start < half; start += size {
			for k := range size / 2 {
				a, b := z[start+k], z[start+k+size/2]*f.twiddle[k*step]
				z[start+k], z[start+k+size/2] = a+b, a-b
			}
		}
	}
	for k := 0; k <= half; k++ {
		a, b := z[k%half], cmplx.Conj(z[(half-k)%half])
		even, d := (a+b)*.5, a-b
		odd := complex(imag(d)*.5, -real(d)*.5) // divide by 2i without a general complex division
		turn := complex(-1, 0)
		if k < half {
			turn = f.twiddle[k]
		}
		v := even + odd*turn
		spectrum[k] = real(v)*real(v) + imag(v)*imag(v)
	}
}

// spectrogram is the mel bands of frames [first, last) of pcm, frame i centred on sample
// i*hop, with the ends of the signal mirrored. Beyond them there is silence.
func (f *front) spectrogram(pcm []float32, first, last int) []float32 {
	out := make([]float32, (last-first)*f.bands)
	var samples [fftSize]float64
	var spectrum [fftSize/2 + 1]float64
	n := len(pcm)
	if f.emphasis != 0 {
		n--
	}
	silent := f.scale(0)
	for t := first; t < last; t++ {
		row := out[(t-first)*f.bands:][:f.bands]
		if t < 0 || t*hop >= len(pcm) {
			for b := range row {
				row[b] = silent
			}
			continue
		}
		from := t*hop - fftSize/2
		if from >= 0 && from+fftSize <= n {
			// Only the first and last few windows can need a reflection.
			if f.emphasis == 0 {
				for i, x := range pcm[from : from+fftSize] {
					samples[i] = float64(x) * f.window[i]
				}
			} else {
				x := pcm[from : from+fftSize+1]
				for i := range samples {
					samples[i] = (float64(x[i+1]) - float64(f.emphasis*float64(x[i]))) * f.window[i]
				}
			}
		} else {
			for i := range samples {
				k := from + i
				if k < 0 {
					k = -k
				}
				if k >= n {
					k = 2*(n-1) - k
				}
				var v float64
				if k >= 0 && k < n {
					v = float64(pcm[k])
					if f.emphasis != 0 {
						v = float64(pcm[k+1]) - float64(f.emphasis*v)
					}
				}
				samples[i] = v * f.window[i]
			}
		}
		power(&samples, &spectrum)
		for b := range f.filters {
			filter := &f.filters[b]
			sum := 0.0
			for i, w := range filter.weights {
				sum += w * spectrum[filter.first+i]
			}
			row[b] = f.scale(sum)
		}
	}
	return out
}

// The letter model was trained on Kaldi's spectrogram: 80 bands from 20 to 7600 Hz of frames
// 25 ms long, whose first starts 7.5 ms before the audio, each with its mean taken out and
// its high frequencies raised.
var letterFront = sync.OnceValue(func() *front {
	f := &front{bands: lettersBands}
	for i := range letterWindow {
		f.window[i] = math.Pow(0.5-0.5*math.Cos(2*math.Pi*float64(i)/(letterWindow-1)), 0.85)
	}
	mel := func(hz float64) float64 { return 1127 * math.Log(1+hz/700) }
	low := mel(20)
	step := (mel(7600) - low) / (lettersBands + 1)
	for b := range lettersBands {
		f.filters = append(f.filters, triangle(func(hz float64) float64 {
			at := (mel(hz)-low)/step - float64(b)
			return min(at, 2-at)
		}))
	}
	return f
})

const letterWindow = 400

// letterMel is the letter model's spectrogram of pcm, levelled so that quiet and loud speech
// look alike. Its last row is held for `after` more.
func letterMel(pcm []float32, after int) []float32 {
	f := letterFront()
	frames := (len(pcm) + hop/2) / hop
	if frames == 0 {
		return nil
	}
	out := make([]float32, frames*lettersBands, (frames+after)*lettersBands)
	var samples [fftSize]float64
	var spectrum [fftSize/2 + 1]float64
	total := 0.0
	for t := range frames {
		mean := 0.0
		for i := range letterWindow {
			k := t*hop + i - (letterWindow-hop)/2
			if k < 0 {
				k = -1 - k
			}
			if k >= len(pcm) {
				k = 2*len(pcm) - 1 - k
			}
			samples[i] = float64(pcm[min(max(k, 0), len(pcm)-1)])
			mean += samples[i]
		}
		mean /= letterWindow
		for i := letterWindow - 1; i >= 0; i-- {
			samples[i] = (samples[i] - mean - float64(0.97*(samples[max(0, i-1)]-mean))) * f.window[i]
		}
		power(&samples, &spectrum)
		for b := range f.filters {
			sum := 0.0
			for i, w := range f.filters[b].weights {
				sum += float64(w * spectrum[f.filters[b].first+i])
			}
			v := math.Log(max(sum, 1.1920929e-07))
			total += v
			out[t*lettersBands+b] = float32(v)
		}
	}
	mean := float32(total / float64(max(1, len(out))))
	for i, v := range out {
		out[i] = min(max((v-mean)/4, -4), 4)
	}
	for range after {
		out = append(out, out[(frames-1)*lettersBands:frames*lettersBands]...)
	}
	return out
}
