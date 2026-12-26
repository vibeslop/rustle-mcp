package acoustics

import "math"

// A short impact may die away before we can follow any pitch. Its
// first few milliseconds can still carry several distinct reflections.
// Use only brief, broadband attacks. A sustained tone produces spurious
// copies at every multiple of its period.
func reflections(mono []float32, rate, at int, o *Onset) []byte {
	if rate != 16000 || len(o.Foreground) == 0 || len(o.Pulses) > 0 || o.Rise < 12 {
		return nil
	}
	// A scrape can start with one very loud click. When most bands
	// stay active past 100 ms the click cannot stand in for the sound.
	n := len(o.Print) / slicesPerPrint
	var early, late int
	for i, v := range o.Print[:n] {
		early += int(v)
		late += int(o.Print[2*n+i])
	}
	if 3*late >= 2*early {
		return nil
	}
	i := (at - 6) * 16
	if i < 0 || i+1024 > len(mono) {
		return nil
	}
	x := mono[i : i+1024]
	var peak, tail float64
	for ms := 2; ms < 13; ms++ {
		v := 0.
		for _, s := range x[16*ms : 16*(ms+1)] {
			v += float64(s) * float64(s)
		}
		peak = max(peak, v)
	}
	for _, s := range x[16*22 : 16*64] {
		tail += float64(s) * float64(s)
	}
	if peak == 0 || peak*42 < 8*tail {
		return nil
	}

	// Divide each frequency by its local RMS to reduce the effect of
	// the microphone and the colour of the initial excitation.
	var z [512]complex128
	for i, v := range x[48:496] {
		z[i] = complex(float64(v), 0)
	}
	fft(z[:])
	var energy [512]float64
	var total float64
	for i, v := range z {
		power := real(v)*real(v) + imag(v)*imag(v)
		energy[i] = power
		total += power
	}
	if total == 0 {
		return nil
	}
	var sum float64
	for j := -6; j <= 6; j++ {
		sum += energy[j&511]
	}
	for i, power := range energy {
		z[i] = complex(math.Sqrt(power/(max(0, sum)+total*(.0001*13/512))), 0)
		sum += energy[(i+7)&511] - energy[(i-6)&511]
	}
	// This spectrum is even. A second forward transform gives the
	// same lags as an inverse transform, apart from an irrelevant gain.
	fft(z[:])
	// Pool neighbouring lags, keeping opposite polarities separate.
	var peaks [192]float64
	high := 0.
	for k := range 96 {
		for j := -2; j <= 2; j++ {
			v := real(z[6+2*k+j]) * float64(3-dist(j, 0))
			if v > 0 {
				peaks[k] += v
			} else {
				peaks[k+96] -= v
			}
		}
		high = max(high, peaks[k], peaks[k+96])
	}
	if high <= 0 {
		return nil
	}
	out := make([]byte, len(peaks))
	for i, x := range peaks {
		out[i] = byte(math.Round(255 * x / high))
	}
	return out
}

type reflective struct {
	mean, norm, projection float64
	limit                  float64
	broad                  bool
}

// Subtract the pattern common to the recording. The same echo can
// otherwise match two entirely different taps. For unit profiles u, v
// and their recording mean m, dot(u-m,v-m) = dot(u,v) - p(u) - p(v)
// where p(u) = dot(u,m) - dot(m,m)/2. Keep just p(u) per tap.
func prepareRoom(v []signature) {
	var room [192]float64
	count := 0
	for i := range v {
		a := &v[i]
		p := a.onset.Reflections
		if len(p) != len(room) {
			continue
		}
		var sum, square float64
		for _, x := range p {
			sum += float64(x)
			square += float64(x) * float64(x)
		}
		mean := sum / float64(len(p))
		if square <= mean*sum {
			continue
		}
		scale := 1 / math.Sqrt(square-mean*sum)
		a.early.mean = mean
		a.early.norm = scale
		count++
		for j, x := range p {
			room[j] += (float64(x) - mean) * scale
		}
	}
	// With just a few strikes the mean may be the very sound we seek.
	if count < 6 {
		return
	}
	// Each doubling brings more opportunities for a chance alignment.
	limit := min(.72, max(.25, math.Log2(float64(count)/2)/8))
	var power float64
	for i := range room {
		room[i] /= float64(count)
		power += room[i] * room[i]
	}
	for i := range v {
		e := &v[i].early
		if e.norm == 0 {
			continue
		}
		var sum float64
		for j, x := range v[i].onset.Reflections {
			sum += (float64(x) - e.mean) * room[j]
		}
		e.projection = sum*e.norm - power/2
		// A short impact may already be silent in the second slice.
		// Require the equivalent of half the bands in its first slice.
		print := v[i].onset.Print
		e.broad = len(print) >= slicesPerPrint && spread(print[:len(print)/slicesPerPrint], 2)
		e.limit = limit
	}
}

func briefImpacts(a, b *signature) bool {
	return a.early.limit > 0 && b.early.limit > 0 && (a.early.broad || b.early.broad)
}

func reflectionScore(a, b *signature) (float64, float64) {
	x, y := a.early, b.early
	direct := (dot(a.onset.Reflections, b.onset.Reflections) - 192*x.mean*y.mean) * x.norm * y.norm
	power := (1 - 2*x.projection) * (1 - 2*y.projection)
	if power <= 1e-8 {
		return direct, 0
	}
	estimate := (direct - x.projection - y.projection) / math.Sqrt(power)
	return direct, estimate
}

func clearReflections(a, b *signature, threshold float64) bool {
	if !briefImpacts(a, b) {
		return false
	}
	raw, detail := reflectionScore(a, b)
	return raw >= .45 && detail >= max(threshold, a.early.limit)
}
