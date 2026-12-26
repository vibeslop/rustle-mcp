package acoustics

import (
	"math"
	"math/bits"
	"slices"
)

// foreground looks for agreement across many bands when the quieter parts of
// an attack are buried. The usual print keeps detail in dB. Here, measure the
// extra RMS amplitude over the preceding noise in three 60 ms windows. This
// gives the loudest changes most of the weight, even under a changing voice.
func (s spectrum) foreground(t int) []byte {
	const width = 6
	if t < 6 || (t+3*width)*s.bands > len(s.db) {
		return nil
	}
	rms := func(lo, hi int, out []float64) {
		for i := lo; i < hi; i++ {
			for k, db := range s.row(i) {
				out[k] += math.Exp2(float64(db) * (math.Ln10 / (10 * math.Ln2)))
			}
		}
		for k, v := range out {
			out[k] = math.Sqrt(v / float64(hi-lo))
		}
	}
	background := make([]float64, s.bands)
	rms(max(0, t-12), t-2, background)
	magnitudes := make([]float64, s.bands*3)
	var total, power, peak float64
	for i := range 3 {
		row := magnitudes[i*s.bands:][:s.bands]
		rms(t+i*width, t+(i+1)*width, row)
		var sum float64
		for k, v := range row {
			added := max(0, v-background[k])
			total += added
			power += added * added
			sum += added
			row[k] = added
		}
		// Suppress a common rise across the whole spectrum.
		floor := 2 * sum / (3 * float64(s.bands))
		for k, v := range row {
			row[k] = max(0, v-floor)
			peak = max(peak, row[k])
		}
	}
	// A couple of strong tones can agree by accident. Only use this comparison
	// when the change occupies the equivalent of at least fourteen equal bins.
	if peak == 0 || total*total < 14*power {
		return nil
	}
	result := make([]byte, len(magnitudes))
	for i, x := range magnitudes {
		result[i] = byte(math.Round(255 * x / peak))
	}
	return result
}

// Two scrapes can share a loud rumble while sounding different higher up.
// Measure the quieter bands too, but only for broad sounds that fade together.
// Averaging in dB over 200 ms reduces the influence of isolated peaks.
const noiseBands = 64

func (s spectrum) noiseProfile(t int, before []float32, rise byte) (profile, contour []byte) {
	if s.bands != noiseBands || t < 6 || (t+21)*s.bands > len(s.db) {
		return nil, nil
	}
	var level, drop, smooth [noiseBands]float64
	for j := 1; j <= 20; j++ {
		for i, v := range s.row(t + j) {
			level[i] += float64(v)
			if j <= 8 {
				drop[i] += float64(v)
			} else if j > 12 {
				drop[i] -= float64(v)
			}
		}
	}
	const last = noiseBands - 1
	for i, x := range level {
		smooth[i] = (level[max(0, i-1)] + x + level[min(last, i+1)]) / 60
	}
	var curve [noiseBands]float64
	var curvature, sum, squares, n float64
	for i, v := range smooth {
		bend := v - (smooth[max(0, i-4)]+smooth[min(last, i+4)])/2
		curvature += bend * bend
		if i >= 4 && i <= last-4 {
			curve[i] = bend
		}
		if v > float64(before[i])+6 {
			d := drop[i] / 8
			sum += d
			squares += d * d
			n++
		}
	}
	scatter := squares*n - sum*sum
	if rise >= 18 && n >= 12 && curvature <= 9*noiseBands && sum >= 6*n && scatter <= 36*n*n {
		profile = make([]byte, noiseBands+2)
	}
	// When the bands fade at similar rates, use the local peaks and
	// valleys too. Broad changes in microphone EQ cancel in the bend.
	if n >= 16 && curvature <= 4.5*4.5*noiseBands && scatter <= 3.5*3.5*n*n {
		contour = make([]byte, noiseBands+2)
	}
	if profile == nil && contour == nil {
		return nil, nil
	}
	// The high mel bands pool more Fourier bins. Give them more
	// weight when estimating how the sound fades across the spectrum.
	peak := math.Round(4 * slices.Max(smooth[:]))
	var weight, band, fall, xx, xy float64
	for i, v := range smooth {
		if v <= float64(before[i])+6 {
			continue
		}
		if profile != nil {
			profile[i+2] = byte(max(1, 255+math.Round(4*v)-peak))
		}
		if contour != nil {
			contour[i+2] = byte(max(1, min(255, 128+math.Round(4*curve[i]))))
		}
		w, x, y := float64(noiseWeight(i)), float64(i), drop[i]/8
		weight += w
		band += w * x
		fall += w * y
		xx += w * x * x
		xy += w * x * y
	}
	// Mean drop, then its change per standard deviation of frequency.
	// A scrape can lose its treble while the rumble underneath stays loud.
	tilt := (xy - band*fall/weight) / math.Sqrt(xx*weight-band*band)
	colour := byte(min(255, max(1, 128+math.Round(4*tilt))))
	if profile != nil {
		profile[0] = byte(min(255, max(0, math.Round(4*fall/weight))))
		profile[1] = colour
	}
	if contour != nil {
		if fall < 4*weight || fall > 25*weight {
			contour = nil
		} else {
			contour[0] = byte(math.Round(4 * fall / weight))
			// A missing part of the spectrum can reverse the tilt.
			if n == noiseBands {
				contour[1] = colour
			}
		}
	}
	return profile, contour
}

func noiseWeight(i int) int { return 1 << (i / 16) }

// Compare only the bands audible in both sounds. Remove the difference
// in overall volume. Each term is measured in squared quarter dB.
func noiseDistance(a, b *Onset) (int, bool) {
	x, y := a.Noise, b.Noise
	if len(x) != noiseBands+2 || len(y) != len(x) || max(len(a.Attack), len(b.Attack)) > 1 || min(len(a.Glide), len(b.Glide)) > 0 {
		return 0, false
	}
	var n, weight, sum, squares int
	for i, v := range x[2:] {
		if v == 0 || y[i+2] == 0 {
			continue
		}
		w, d := noiseWeight(i), int(v)-int(y[i+2])
		sum += d * w
		squares += d * d * w
		weight += w
		n++
	}
	if n < 12 {
		return 0, false
	}
	drop, tilt := int(x[0])-int(y[0]), int(x[1])-int(y[1])
	// Two parts spectral shape and one part each for the two decay cues.
	variance := 2 * (weight*squares - sum*sum)
	return (variance+weight*weight-1)/(weight*weight) + drop*drop + tilt*tilt, true
}

func differentNoise(a, b *Onset, crowded bool) bool {
	// Even with the same average spectrum, the upper bands of one
	// sound can die away while the lower bands of the other do.
	if tilt, ok := tiltDifference(a, b); ok {
		if tilt >= 6 {
			return true
		}
		// With many alternatives, check every pair against a tighter
		// limit. Otherwise a middle example can join two distinct groups.
		if crowded {
			if d, ok := shapeDistance(a, b); ok && d > 9*contourUnit/4 {
				return true
			}
		}
	}
	if d, ok := noiseDistance(a, b); ok {
		return d > 64 && !sameContour(a, b)
	}
	d, ok := contourDistance(a, b)
	return ok && d > 5*contourUnit && !timedTogether(*a, *b, .26)
}

// Zero marks an inaudible band. A steady fall has
// one third the weight of the shape, all in squared quarter dB.
const contourUnit = 3 * 4 * 4

func tiltDifference(a, b *Onset) (int, bool) {
	x, y := a.Contour, b.Contour
	if len(x) != noiseBands+2 || len(y) != len(x) || x[1] == 0 || y[1] == 0 {
		return 0, false
	}
	return dist(int(x[1]), int(y[1])), true
}

// Changing microphone response can make the bass or treble louder
// without moving the peaks between them. Require close agreement in
// the local shape and in how the sound fades across the whole spectrum.
func sameContour(a, b *Onset) bool {
	if delta, ok := tiltDifference(a, b); !ok || delta > 4 || min(a.Rise, b.Rise) < 24 {
		return false
	}
	d, ok := shapeDistance(a, b)
	return ok && d <= contourUnit
}

func contourDistance(a, b *Onset) (int, bool) {
	if len(a.Noise) > 0 && len(b.Noise) > 0 {
		return 0, false
	}
	return shapeDistance(a, b)
}

func shapeDistance(a, b *Onset) (int, bool) {
	x, y := a.Contour, b.Contour
	if len(x) != noiseBands+2 || len(y) != len(x) || len(a.Glide) > 0 && len(b.Glide) > 0 {
		return 0, false
	}
	var n, total, weight int
	for i, u := range x[2:] {
		v := y[i+2]
		if u == 0 || v == 0 {
			continue
		}
		w, d := noiseWeight(i), int(u)-int(v)
		total += w * d * d
		weight += w
		n++
	}
	if n < 16 {
		return 0, false
	}
	drop := int(x[0]) - int(y[0])
	return (3*total+weight-1)/weight + drop*drop, true
}

const (
	closeNoise   = 22
	similarNoise = 40
)

// A group of scrapes can all just clear the veto. Require at least
// one closer agreement for every two members.
func weakNoiseGroup(hits []Onset, crowded bool) bool {
	measured := false
	for _, h := range hits {
		if len(h.Noise) != 0 {
			measured = true
		} else if !crowded || h.Rise < 20 || len(h.Attack) > 0 {
			return false
		}
	}
	if !measured {
		return false
	}
	limit := similarNoise
	if crowded {
		limit = closeNoise
	}
	close := 0
	for i, a := range hits {
		for _, b := range hits[:i] {
			if d, ok := noiseDistance(&a, &b); ok && d <= limit || !crowded && sameContour(&a, &b) {
				close++
				if 2*close >= len(hits) {
					return false
				}
			}
		}
	}
	return true
}

// Smooth within each slice. Keep the timing intact and require the
// sound to last into the last slice, since many clicks have similar
// envelopes. Only borderline comparisons need this measurement.
func (s *signature) smooth() []byte {
	if s.smoothed != nil {
		return s.smoothed
	}
	s.smoothed = []byte{}
	p := s.onset.Print
	if len(p) != slicesPerPrint*noiseBands {
		return nil
	}
	var start, end int
	for i := range noiseBands {
		start += int(p[i])
		end += int(p[2*noiseBands+i])
	}
	if 3*end < 2*start {
		return nil
	}
	s.smoothed = make([]byte, len(p))
	for row := range slicesPerPrint {
		lo := row * noiseBands
		var before int
		for i, x := range p[lo : lo+noiseBands] {
			after := 0
			if i+1 < noiseBands {
				after = int(p[lo+i+1])
			}
			s.smoothed[lo+i] = byte((before + 2*int(x) + after + 2) / 4)
			before = int(x)
		}
	}
	return s.smoothed
}

func similarBands(a, b *signature) bool {
	x, y := a.smooth(), b.smooth()
	if len(x) == 0 || len(y) == 0 {
		return false
	}
	xy := dot(x, y)
	return xy > 0 && xy >= strongMatch*math.Sqrt(dot(x, x)*dot(y, y))
}

// A broad band can shift slightly with pressure. Compare the slopes
// across four mel bands, averaged over the attack, to distinguish a
// shared envelope from bumps and dips at the same frequencies.
func sameSlopes(a, b []byte, threshold float64) bool {
	const n = noiseBands
	if len(a) != 3*n || len(b) != 3*n {
		return false
	}
	level := func(p []byte, i int) int {
		return int(p[i]) + int(p[i+n]) + int(p[i+2*n])
	}
	var xx, yy, xy float64
	for i := range n - 4 {
		x := float64(level(a, i) - level(a, i+4))
		y := float64(level(b, i) - level(b, i+4))
		xx += x * x
		yy += y * y
		xy += x * y
	}
	return xy > 0 && xy >= threshold*math.Sqrt(xx*yy)
}

// A short flutter can disappear in a 60 ms average. Keep spectral peaks
// above the background that also stand out by 3 dB on average against
// the frames 20 ms either side. Require several different times and
// bands so a single broadband click cannot qualify.
func (s spectrum) bursts(t int, before []float32) []uint64 {
	const frames = 18
	if t < 6 || s.bands > 64 || (t+frames+3)*s.bands > len(s.db) {
		return nil
	}
	var all uint64
	var peaks [frames]uint64
	rows := 0
	for i := range peaks {
		j := t + i + 1
		now := s.row(j)
		lo, hi := s.row(j-2), s.row(j+2)
		floor := slices.Max(now) - 26
		for k := 1; k < len(now)-1; k++ {
			v := now[k]
			if v >= floor && v >= before[k]+4 && v >= max(now[k-1], now[k+1]) &&
				v >= max(lo[k], hi[k]) && 2*v >= lo[k]+hi[k]+6 {
				peaks[i] |= 1 << k
			}
		}
		if peaks[i] != 0 {
			rows++
			all |= peaks[i]
		}
	}
	if rows < 6 || bits.OnesCount64(all) < 8 {
		return nil
	}
	return peaks[:]
}

// Two sweeps can light up the same bands at different speeds. Follow the
// strongest new peak every 10 ms. Parabolic interpolation between bands
// keeps a slow change in pitch visible without a second spectrogram.
func (s spectrum) glide(t int, before []float32) []byte {
	var path [28]byte
	if t < 6 || s.bands > 64 || (t+len(path))*s.bands > len(s.db) {
		return nil
	}
	for i := range path {
		row := s.row(t + i)
		k, peak := 0, slices.Max(row)-10
		for j := 1; j+1 < len(row); j++ {
			if row[j] > peak && row[j] >= before[j]+6 && row[j] > row[j-1] && row[j] >= row[j+1] {
				k, peak = j, row[j]
			}
		}
		if k != 0 {
			delta := float64(row[k+1]-row[k-1]) / max(.001, float64(2*peak-row[k+1]-row[k-1]))
			path[i] = byte(4*k + int(math.Round(2*delta)))
		}
	}
	// Ignore stationary notes and jumps between competing harmonics.
	// Require 80 ms of smooth motion spanning two bands, or 120 ms for one.
	var out []byte
	for i, j := 0, 0; i < len(path); i = j {
		j = i + 1
		if path[i] == 0 {
			continue
		}
		lo, hi := path[i], path[i]
		for j < len(path) && path[j] != 0 && dist(int(path[j]), int(path[j-1])) <= 13 {
			if j >= i+2 && dist(int(path[j])+int(path[j-2]), 2*int(path[j-1])) > 3 {
				break
			}
			lo, hi = min(lo, path[j]), max(hi, path[j])
			j++
		}
		if j-i >= 8 && (hi-lo >= 8 || j-i >= 12 && hi-lo >= 4) {
			if out == nil {
				out = make([]byte, len(path))
			}
			copy(out[i:j], path[i:j])
		}
	}
	return out
}

// A sweep can follow almost the same pitch curve yet fade much faster.
// Only keep the slope when every 10 ms level is within 1 dB of the line
// through the means of the first and second 100 ms.
func glideDrop(level []byte) byte {
	var first, last int
	for i := range 10 {
		first += int(level[i])
		last += int(level[i+10])
	}
	if first <= last {
		return 0
	}
	drop := float64(first-last) / 10
	for i, v := range level {
		want := float64(first)/10 - (float64(i)-4.5)*drop/10
		if math.Abs(float64(v)-want) > 1 {
			return 0
		}
	}
	return byte(min(255, math.Round(drop*4)))
}

func differentGlideDrop(a, b *Onset) bool {
	return min(a.GlideDrop, b.GlideDrop) > 0 && dist(int(a.GlideDrop), int(b.GlideDrop)) > 5
}

// Allow one timing offset and one pitch offset across the sweep. The
// variance after subtracting the mean shift measures the shape alone.
// Six clear frames can rule a match out. Require twelve to confirm one.
func glides(first, second Onset, strict bool) (agree, conflict bool) {
	a, b := first.Glide, second.Glide
	if len(a) < 6 || len(a) != len(b) {
		return false, false
	}
	if differentGlideDrop(&first, &second) {
		return false, true
	}
	measured, plausible := false, false
	// An imprecise start may be two frames off. For a clear strike we
	// already know the start to within a millisecond. Allowing
	// a wider shift makes unrelated sweeps line up by chance.
	center, radius, step := 0, 20, 5
	if min(first.Rise, second.Rise) >= 20 {
		center, radius, step = int(first.Offset)-int(second.Offset), 1, 1
	}
	maxVariance := 75
	if strict {
		maxVariance = 30
	}
	maxShift := 25
	if movingPeaks(&first, &second) {
		// When several tones move together, allow a little more
		// transposition. The shape still has to agree as closely.
		maxShift = 50
	}
	for shift := center - radius; shift <= center+radius; shift += step {
		x, y, steps := a, b, shift
		if shift < 0 {
			x, y, steps = b, a, -shift
		}
		if steps >= len(x)*10 {
			continue
		}
		x, fraction := x[steps/10:], steps%10
		next := min(1, fraction)
		n, sum, square := 0, 0, 0
		for i := range len(x) - next {
			if x[i] != 0 && x[i+next] != 0 && y[i] != 0 {
				d := (10-fraction)*int(x[i]) + fraction*int(x[i+next]) - 10*int(y[i])
				sum += d
				square += d * d
				n++
			}
		}
		if n < 6 {
			continue
		}
		measured = true
		// Interpolation gives fortieths of a band. Scale variance by n².
		variance := n*square - sum*sum
		if n >= 12 && dist(sum, 0) <= maxShift*n && variance <= maxVariance*n*n {
			return true, false
		}
		if dist(sum, 0) <= 35*n && variance <= 125*n*n {
			plausible = true
		}
	}
	return false, measured && !plausible
}

// The detected starts can differ by a frame or two. Use one shift
// throughout. Matching isolated peaks at arbitrary times is too easy.
func sameBursts(a, b []uint64, threshold float64) bool {
	if len(a) < 6 || len(a) != len(b) {
		return false
	}
	count := func(rows []uint64) int {
		n := 0
		for _, row := range rows {
			n += bits.OnesCount64(row)
		}
		return n
	}
	need := threshold * math.Sqrt(float64(count(a)*count(b)))
	for shift := -2; shift <= 2; shift++ {
		x, y := a[max(0, shift):], b[max(0, -shift):]
		var bands uint64
		hits, frames := 0, 0
		for i := range min(len(x), len(y)) {
			if common := x[i] & y[i]; common != 0 {
				bands |= common
				hits += bits.OnesCount64(common)
				frames++
			}
		}
		if frames >= 6 && bits.OnesCount64(bands) >= 8 && float64(hits) >= need {
			return true
		}
	}
	return false
}

// A coarse power change alone is easy to confuse with an echo. Look for an
// abrupt rise that lasts another two frames in the same frequency bands.
func (s spectrum) changes(level []byte) []float32 {
	change := make([]float32, len(level))
	for k := 9; k < len(level)-9; k++ {
		if int(level[k])+int(level[k+1])+int(level[k+2]) < 3*42 {
			continue
		}
		// A falling sweep enters new bands as it dies away. Compare
		// 30 ms averages so beating tones don't look like new attacks.
		sum := func(i int) int { return int(level[i]) + int(level[i+1]) + int(level[i+2]) }
		if max(sum(k-9), sum(k-7))-sum(k+1) > 3*3 {
			continue
		}
		a, b, c := s.row(k-7), s.row(k-4), s.row(k-2)
		now, after := s.row(k+1), s.row(k+3)
		floor := slices.Max(now) - 24
		var rise float32
		for i, x := range now {
			v := min(x, after[i])
			if v < floor {
				continue
			}
			// A tone crossing a filter boundary can sound like an
			// attack in that band alone. Check its immediate neighbours.
			adjacent := max(c[max(0, i-1)], c[min(s.bands-1, i+1)])
			d := min(36, v-max(a[i], b[i], c[i], adjacent-4)) - 4
			if d > 0 {
				rise += d * d
			}
		}
		change[k] = rise
	}
	return change
}

// Listen for bands that swell or dip over 40 ms. A straight fade in
// dB and a fixed microphone response cancel in the second difference.
// Remove the mean across frequencies so that a common change in volume
// cannot by itself match two sounds.
const fluxFrames = 15

func (s spectrum) flux(t int, before []float32) []uint64 {
	if t < 6 || s.bands != noiseBands || len(before) < s.bands || (t+fluxFrames+4)*s.bands > len(s.db) {
		return nil
	}
	var result [fluxFrames]uint64
	for i := range result {
		a, mid, b := s.row(t+i), s.row(t+i+2), s.row(t+i+4)
		var up, down uint32
		var mean float32
		var change [32]float32
		var audible uint32
		for j := range change {
			k := 2 * j
			x, y := a[k]+a[k+1], b[k]+b[k+1]
			// The mean of two adjacent bands must rise 3 dB above
			// the preceding noise at both ends of the interval.
			if min(x, y) >= before[k]+before[k+1]+6 {
				audible |= 1 << j
			}
			change[j] = x + y - 2*(mid[k]+mid[k+1])
			mean += change[j]
		}
		mean /= float32(len(change))
		// Four units represent 1 dB at the midpoint.
		for j, v := range change {
			if v >= mean+4 {
				up |= 1 << j
			} else if v <= mean-4 {
				down |= 1 << j
			}
		}
		result[i] = uint64(audible&up)<<32 | uint64(audible&down)
	}
	return result[:]
}

// Two 32-bit masks per frame store opposite directions. A rise against
// a fall subtracts a vote. Allow one frame of onset error either way.
func fluxScore(x, y []uint64) float64 {
	if len(x) != fluxFrames || len(y) != fluxFrames {
		return 0
	}
	var xx, yy, best int
	for i, u := range x {
		xx += bits.OnesCount64(u)
		yy += bits.OnesCount64(y[i])
	}
	for lag := -1; lag <= 1; lag++ {
		a, b := x[max(0, lag):], y[max(0, -lag):]
		var common int
		for i := range min(len(a), len(b)) {
			u, v := a[i], b[i]
			common += bits.OnesCount64(u&v) - bits.OnesCount64(u&bits.RotateLeft64(v, 32))
		}
		best = max(best, common)
	}
	// A handful of aligned changes in a quiet tail carry little weight.
	const floor = 3 * 32
	return float64(best) / math.Sqrt(float64(max(xx, floor)*max(yy, floor)))
}
