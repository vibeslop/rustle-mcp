package acoustics

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Tone is a line in the spectrum that lasts: a beep, a hum, a whine, a siren's wail. Tones are
// followed one by one, so a beep under a talking voice and a whine rising past it stay apart.
type Tone struct {
	Start, End float64
	// From and To are its first and last pitch, Low and High its range, in Hz.
	From, To, Low, High float64
	Shape               Shape
	// Strikes is how many times it sounded, and Every the seconds between when they are even;
	// for a wavering tone, the seconds of one wave.
	Strikes int
	Every   float64
	// Above is how far it stands out of the sound around it, in dB.
	Above float64
	// Drift is how many semitones a wavering tone ends above where it began, wave for wave.
	Drift float64
	path  *line
}

// Voice is whether a talking voice could have made it, whose own pitch bends and holds like
// this. It is for who knows that somebody talks meanwhile.
func (t *Tone) Voice() bool {
	length := t.End - t.Start
	if t.Shape == Steady {
		// A voice comes back to a pitch now and then, but not as clear as a beep's.
		return t.Strikes == 1 && length < 0.8 || t.Strikes > 1 && t.Above < 30
	}
	return t.High < 500 && length < 5
}

// Chords puts together the steady tones that sound as one: a horn's two notes, a bell's many.
func Chords(tones []Tone) [][]Tone {
	var out [][]Tone
	for _, t := range tones {
		k := slices.IndexFunc(out, func(c []Tone) bool {
			o := c[0]
			return t.Shape == Steady && o.Shape == Steady && t.Strikes == o.Strikes &&
				math.Abs(t.Start-o.Start) < 0.3 && math.Min(t.End, o.End)-math.Max(t.Start, o.Start) > 0.6*math.Min(t.End-t.Start, o.End-o.Start)
		})
		if k < 0 {
			out = append(out, []Tone{t})
		} else {
			out[k] = append(out[k], t)
		}
	}
	return out
}

// Pitch says what a chord's tones do, in a few words.
func Pitch(chord []Tone) string {
	round := func(hz float64) string {
		return strconv.FormatFloat(hz, 'f', 0, 64)
	}
	rough := func(low, high float64) string {
		near := func(hz float64) string { return round(math.Round(hz/10) * 10) }
		return near(low) + "-" + near(high) + "Hz"
	}
	switch t := chord[0]; t.Shape {
	case Rising:
		return "rising " + rough(t.From, t.To)
	case Falling:
		return "falling " + rough(t.From, t.To)
	case Wavering:
		text := "wavering " + rough(t.Low, t.High)
		if t.Every > 0 {
			text += fmt.Sprintf(" every %.2gs", t.Every)
		}
		if t.Drift > 3 {
			text += " climbing slowly"
		} else if t.Drift < -3 {
			text += " sinking slowly"
		}
		return text
	}
	// The four clearest, from the lowest.
	clear := slices.Clone(chord)
	slices.SortStableFunc(clear, func(a, b Tone) int { return cmp.Compare(b.Above, a.Above) })
	clear = clear[:min(4, len(clear))]
	slices.SortStableFunc(clear, func(a, b Tone) int { return cmp.Compare(a.Low, b.Low) })
	notes := make([]string, len(clear))
	for i, t := range clear {
		notes[i] = round(t.Low)
	}
	return strings.Join(notes, "+") + "Hz"
}

// Swoop is the pitches a sudden sound runs between when it is over too soon to be followed as
// a tone: a zap, a chirp, a drop of water. ok is false when it does nothing of the kind.
func (a *Audio) Swoop(at float64) (from, to float64, ok bool) {
	x := a.cut(at, at+0.3).mono()
	const size = 512
	hop := a.Rate / 100
	buffer := make([]complex128, size)
	var notes []float64
	loudest := math.Inf(-1)
	for n := 0; n+size <= len(x); n += hop {
		for i := range buffer {
			buffer[i] = complex(float64(x[n+i])*(0.5-0.5*math.Cos(2*math.Pi*float64(i)/size)), 0)
		}
		fft(buffer)
		total, top := 0.0, 1
		power := make([]float64, size/2)
		for k := 1; k < size/2; k++ {
			power[k] = real(buffer[k])*real(buffer[k]) + imag(buffer[k])*imag(buffer[k])
			total += power[k]
			if power[k] > power[top] {
				top = k
			}
		}
		// A fast one is smeared, over more the higher it is, but still most of what sounds.
		near, sum, wide := 0.0, 0.0, max(4, top/5)
		for k := max(1, top-wide); k <= min(size/2-1, top+wide); k++ {
			near, sum = near+power[k], sum+float64(power[k]*float64(k))
		}
		level := decibels(total)
		loudest = max(loudest, level)
		if near < 0.7*total || level < loudest-30 {
			break
		}
		notes = append(notes, 12*math.Log2(sum/near*float64(a.Rate)/size))
	}
	if len(notes) < 5 {
		return 0, 0, false
	}
	net := notes[len(notes)-1] - notes[0]
	for i := 1; i < len(notes); i++ {
		if (notes[i]-notes[i-1])*net < -math.Abs(net) {
			return 0, 0, false
		}
	}
	hz := func(note float64) float64 { return math.Pow(2, note/12) }
	return hz(notes[0]), hz(notes[len(notes)-1]), math.Abs(net) >= 5
}

// Shape is what a tone's pitch does.
type Shape int

const (
	Steady Shape = iota
	Rising
	Falling
	Wavering
)

const (
	// toneWindow is 64 ms: long enough to part a hum from its neighbour, short enough to
	// follow a siren.
	toneWindow = 0.064
	toneHop    = 0.02
	// toneAbove is how far, in dB, a peak stands out of the spectrum around it.
	toneAbove = 15
	// cliff is how far, in dB, the spectrum falls within a few bins only where it was cut.
	cliff = 20
	// tonePeaks is how many are followed at once.
	tonePeaks = 24
	// toneFaint is the level in dBFS below which nobody would notice one.
	toneFaint = -65
	// toneLost is how many hops a tone may be covered for and go on.
	toneLost = 4
	// joinWithin is the hops a tone can go unheard and be taken up again where it was heading.
	joinWithin = 25
	// toneLength is the shortest tone told by itself, in seconds, and toneClear how far it has
	// to stand out, in dB: a vowel holds a pitch as well, but not for as long.
	toneLength, toneClear = 0.4, 20
	// toneInterval is the longest pause between beeps that belong together.
	toneInterval = 5
)

type peak struct{ hz, level, above float64 }

// line is a peak followed from hop to hop.
type line struct {
	first int
	at    []int
	peaks []peak
	slope float64 // of the logarithm of the pitch, each hop
}

func (l *line) last() (int, peak) { return l.at[len(l.at)-1], l.peaks[len(l.peaks)-1] }

// Tones finds the tones, in order. A voice's and an instrument's pitch are lines as well, but
// the one never holds still or glides on, and the other is left to who knows it is music.
func (a *Audio) Tones() []Tone {
	lines, heard := a.lines()
	var out []Tone
	for _, l := range lines {
		if t, ok := l.tone(); ok {
			out = append(out, t)
		}
	}
	out = again(overtones(out), heard)
	return slices.DeleteFunc(out, func(t Tone) bool {
		long := t.End-t.Start >= toneLength || t.Strikes >= 3
		return !long || t.Above < toneClear
	})
}

type followed struct {
	lines []*line
	heard [][]peak
}

// lines are the peaks followed, and heard the peaks themselves, hop by hop.
func (a *Audio) lines() ([]*line, [][]peak) {
	if a.followed == nil {
		a.followed = &followed{}
		a.followed.lines, a.followed.heard = a.followPeaks()
	}
	return a.followed.lines, a.followed.heard
}

func (a *Audio) followPeaks() (lines []*line, heard [][]peak) {
	x := a.mono()
	size := 1
	for float64(size) < toneWindow*float64(a.Rate) {
		size <<= 1
	}
	hop := int(toneHop * float64(a.Rate))
	window := make([]float64, size)
	for i := range window {
		window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(size))
	}
	var active, done []*line
	buffer := make([]complex128, size)
	one, two := make([]float64, size/2), make([]float64, size/2)
	space := make([]float64, 0, 96)
	// Two real frames go through one complex transform.
	heard = make([][]peak, len(x)/hop+2)
	for n := 0; n*hop < len(x); n += 2 {
		silent := true
		for i := range buffer {
			var v [2]float64
			for k := range v {
				if j := (n+k)*hop + i - size/2; j >= 0 && j < len(x) {
					v[k] = float64(x[j]) * window[i]
				}
			}
			silent = silent && math.Abs(v[0]) < 1e-4 && math.Abs(v[1]) < 1e-4
			buffer[i] = complex(v[0], v[1])
		}
		if silent {
			continue
		}
		fft(buffer)
		scale := 16 / float64(size*size) // a full-scale sine reads 0 dB
		for k := 1; k < size/2; k++ {
			p, q := buffer[k], buffer[size-k]
			re1, im1 := real(p)+real(q), imag(p)-imag(q)
			re2, im2 := imag(p)+imag(q), real(q)-real(p)
			one[k] = decibels((re1*re1 + im1*im1) / 4 * scale)
			two[k] = decibels((re2*re2 + im2*im2) / 4 * scale)
		}
		for k, spectrum := range [][]float64{one, two} {
			heard[n+k] = peaks(spectrum, float64(a.Rate)/float64(size), space)
			active, done = follow(active, done, heard[n+k], n+k)
		}
	}
	return joined(append(done, active...)), heard
}

// Partition only the half containing the median. These neighbourhoods
// contain at most 32 values and are measured thousands of times a second.
func middle(x []float64) float64 {
	pos := len(x) / 2
	for len(x) > 1 {
		pivot := x[pos]
		i, j := 0, len(x)-1
		for i <= j {
			for x[i] < pivot {
				i++
			}
			for x[j] > pivot {
				j--
			}
			if i <= j {
				x[i], x[j] = x[j], x[i]
				i++
				j--
			}
		}
		if pos <= j {
			x = x[:j+1]
		} else if pos >= i {
			x = x[i:]
			pos -= i
		} else {
			return pivot
		}
	}
	return x[0]
}

// peaks are the spectrum's clearest maxima, the loudest first.
func peaks(spectrum []float64, width float64, space []float64) []peak {
	// What is around a bin is the median of the 32 near it, taken every 16.
	const block = 16
	// The high end is often quiet. The scan moves forward, so only
	// measure the two neighbourhoods around an audible local maximum.
	around := func(b int) float64 {
		space = append(space[:0], spectrum[max(1, b*block-block/2):min(len(spectrum), (b+1)*block+block/2)]...)
		return middle(space)
	}
	last := -2
	var left, right float64
	var out []peak
	for k := 3; k+1 < len(spectrum); k++ {
		v := spectrum[k]
		if v < toneFaint || v < spectrum[k-1] || v <= spectrum[k+1] {
			continue
		}
		at := (float64(k)+0.5)/block - 0.5
		b := min(max(0, int(at)), len(spectrum)/block-2)
		if b != last {
			if b == last+1 {
				left = right
			} else {
				left = around(b)
			}
			right = around(b + 1)
			last = b
		}
		mix := min(max(0, at-float64(b)), 1)
		above := v - (float64(left*(1-mix)) + float64(right*mix))
		if above < toneAbove {
			continue
		}
		// Compression and resampling cut the highs off, and what is loud up to the cut stands
		// far out of the nothing past it. A tone stands out of the loud side as well.
		if left-right > cliff && k > 2*block {
			space = append(space[:0], spectrum[k-2-block:k-2]...)
			if above = min(above, v-middle(space)); above < toneAbove {
				continue
			}
		}
		l, r := spectrum[k-1], spectrum[k+1]
		shift := 0.0
		if bend := l - 2*v + r; bend < 0 {
			shift = 0.5 * (l - r) / bend
		}
		out = append(out, peak{(float64(k) + shift) * width, v, above})
	}
	slices.SortFunc(out, func(a, b peak) int { return cmp.Compare(b.level, a.level) })
	return out[:min(len(out), tonePeaks)]
}

// follow gives each line the peak nearest to where it was heading.
func follow(active, done []*line, found []peak, n int) (still, ended []*line) {
	taken := make([]bool, len(found))
	for _, l := range active {
		at, p := l.last()
		heading := p.hz * math.Exp(l.slope*float64(n-at))
		best, near := -1, max(10, 0.025*heading)
		for i, q := range found {
			if off := math.Abs(q.hz - heading); !taken[i] && off < near && math.Abs(q.level-p.level) < 25 {
				best, near = i, off
			}
		}
		// Alone and as loud as before, it is the same tone, however fast it swings.
		if best < 0 && len(l.at) >= 4 && n-at == 1 && len(found) > 0 && !taken[0] && math.Abs(found[0].level-p.level) < 6 &&
			(len(found) == 1 || found[1].level < found[0].level-15) && math.Abs(found[0].hz-p.hz) < 0.08*p.hz {
			best = 0
		}
		if best >= 0 {
			taken[best] = true
			l.slope += 0.2 * (math.Log(found[best].hz/p.hz)/float64(n-at) - l.slope)
			l.at, l.peaks = append(l.at, n), append(l.peaks, found[best])
		}
		if best >= 0 || n-at <= toneLost {
			still = append(still, l)
		} else {
			done = append(done, l)
		}
	}
	for i, q := range found {
		if !taken[i] {
			still = append(still, &line{first: n, at: []int{n}, peaks: []peak{q}})
		}
	}
	return still, done
}

// joined puts together the pieces of a line that something louder broke: one that starts where
// another was heading goes on with it.
func joined(lines []*line) []*line {
	slices.SortStableFunc(lines, func(a, b *line) int { return cmp.Compare(a.first, b.first) })
	var out []*line
	for _, l := range lines {
		var best *line
		near := 0.045
		if len(l.at) >= 4 {
			for _, o := range out {
				// Where two cross, the one may have gone off with the other's peaks. What it
				// followed from there on isn't its own.
				keep, _ := slices.BinarySearch(o.at, l.first)
				if keep < 8 || l.first-o.at[keep-1] > min(joinWithin, keep) || len(o.at)-keep > joinWithin {
					continue
				}
				if off := math.Abs(math.Log(l.peaks[0].hz) - heading(o.at[:keep], o.peaks[:keep], l.first)); off < near {
					best, near = o, off
				}
			}
		}
		if best == nil {
			out = append(out, l)
			continue
		}
		keep, _ := slices.BinarySearch(best.at, l.first)
		best.at, best.peaks = append(best.at[:keep], l.at...), append(best.peaks[:keep], l.peaks...)
	}
	return out
}

// heading is the logarithm of the pitch a line would have at hop n, going on as it went.
func heading(at []int, peaks []peak, n int) float64 {
	k := max(0, len(at)-25)
	var st, sy, stt, sty float64
	count := float64(len(at) - k)
	for i := k; i < len(at); i++ {
		t, y := float64(at[i]-n), math.Log(peaks[i].hz)
		st, sy, stt, sty = st+t, sy+y, stt+t*t, sty+t*y
	}
	bend := (count*sty - st*sy) / (count*stt - st*st)
	return (sy - bend*st) / count
}

// tone is what a line amounts to; false when it is too short or too restless to be one.
func (l *line) tone() (Tone, bool) {
	n := len(l.at)
	last, _ := l.last()
	length := float64(last-l.first) * toneHop
	if length < 0.1 || 10*n < 7*(last-l.first) {
		return Tone{}, false
	}
	// Semitones, each the middle of five, so one strayed reading doesn't bend the line.
	notes, above := make([]float64, n), make([]float64, n)
	for i := range notes {
		var near []float64
		for _, p := range l.peaks[max(0, i-2):min(n, i+3)] {
			near = append(near, 12*math.Log2(p.hz))
		}
		slices.Sort(near)
		notes[i], above[i] = near[len(near)/2], l.peaks[i].above
	}
	slices.Sort(above)
	sorted := slices.Sorted(slices.Values(notes))
	low, high := sorted[n/20], sorted[n-1-n/20]
	hz := func(note float64) float64 { return math.Pow(2, note/12) }
	t := Tone{Start: float64(l.first) * toneHop, End: float64(last) * toneHop, From: hz(notes[0]), To: hz(notes[n-1]), Low: hz(low), High: hz(high), Strikes: 1, Above: above[n/2], path: l}
	if high-low <= 0.7 {
		middle := hz(sorted[n/2])
		t.From, t.To, t.Low, t.High = middle, middle, middle, middle
		return t, t.Above >= toneAbove+3
	}
	if length < 0.8 || high-low < 2 {
		return Tone{}, false
	}
	turns := reversals(notes, 0.4*(high-low))
	switch net := notes[n-1] - notes[0]; {
	case len(turns) == 0 && math.Abs(net) >= 3:
		t.Shape = Rising
		if net < 0 {
			t.Shape = Falling
		}
	case len(turns) >= 2:
		t.Shape = Wavering
		if part := n / 3; len(turns) >= 6 {
			middle := func(notes []float64) float64 { return slices.Sorted(slices.Values(notes))[len(notes)/2] }
			t.Drift = middle(notes[n-part:]) - middle(notes[:part])
		}
		if len(turns) >= 3 {
			// From crest to crest is two turns.
			gap, even := float64(l.at[turns[len(turns)-1]]-l.at[turns[0]])/float64(len(turns)-1), true
			for i := 2; i < len(turns); i++ {
				even = even && math.Abs(float64(l.at[turns[i]]-l.at[turns[i-2]])-2*gap) < 0.5*gap
			}
			if even {
				t.Every = 2 * gap * toneHop
			}
		}
	default:
		return Tone{}, false
	}
	return t, true
}

// reversals are where the notes turn back by more than least.
func reversals(notes []float64, least float64) []int {
	var out []int
	low, high, way := 0, 0, 0
	for i, v := range notes {
		if v > notes[high] {
			high = i
		}
		if v < notes[low] {
			low = i
		}
		if way >= 0 && notes[high]-v > least {
			if way > 0 {
				out = append(out, high)
			}
			way, low = -1, i
		} else if way <= 0 && v-notes[low] > least {
			if way < 0 {
				out = append(out, low)
			}
			way, high = 1, i
		}
	}
	return out
}

// overtones leaves out the tones that are only another's: heard while it is, at a whole
// number of times its pitch.
func overtones(tones []Tone) []Tone {
	slices.SortStableFunc(tones, func(a, b Tone) int { return cmp.Compare(a.Low, b.Low) })
	var out []Tone
	for _, t := range tones {
		if !slices.ContainsFunc(out, func(o Tone) bool { return t.path.over(o.path) }) {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b Tone) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

func (l *line) over(o *line) bool {
	shared, whole, i := 0, 0, 0
	for k, n := range l.at {
		for i < len(o.at) && o.at[i] < n {
			i++
		}
		if i == len(o.at) {
			break
		}
		if o.at[i] == n {
			shared++
			times := l.peaks[k].hz / o.peaks[i].hz
			if near := math.Round(times); near >= 2 && math.Abs(times-near) < 0.03*near {
				whole++
			}
		}
	}
	return 2*shared > len(l.at) && 4*whole > 3*shared
}

// again finds each steady tone every time it sounded: six beeps are one line. The pitch is
// looked for in what was heard at every hop, since a voice or a whine crossing a beep takes
// its line along.
func again(tones []Tone, heard [][]peak) []Tone {
	var out, steady []Tone
	for _, t := range tones {
		if t.Shape == Steady {
			steady = append(steady, t)
		} else {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(steady, func(a, b Tone) int { return cmp.Compare(b.Above, a.Above) })
	var told []Tone
	for _, t := range steady {
		if slices.ContainsFunc(told, func(o Tone) bool {
			return math.Abs(t.Low/o.Low-1) < 0.02 && t.Start > o.Start-0.1 && t.End < o.End+0.1
		}) {
			continue
		}
		if at, length := sounding(t, heard); len(at) >= 3 {
			// Three or four far apart may be chance, unless their pace is exact.
			loose, rare := 0.2, 15.0
			switch len(at) {
			case 3:
				loose, rare = 0.08, 5
			case 4:
				loose, rare = 0.15, 8
			}
			every, ok := even(at, loose)
			// Something gliding across the pitch sounds like one more.
			for i := 0; !ok && len(at) >= 6 && i < len(at); i++ {
				if rest := slices.Delete(slices.Clone(at), i, i+1); math.Abs(at[i]-t.Start) >= 0.3 {
					if every, ok = even(rest, loose); ok {
						at = rest
					}
				}
			}
			if ok && every < rare*length {
				t.Start, t.End, t.Strikes, t.Every = at[0], at[len(at)-1]+length, len(at), every
			}
		}
		told = append(told, t)
	}
	// An overtone that was told apart by a hair is still one: it sounds whenever the other does.
	for _, t := range told {
		if !slices.ContainsFunc(told, func(o Tone) bool {
			times := t.Low / o.Low
			whole := math.Round(times)
			same := math.Abs(t.Start-o.Start) < 0.25 && math.Abs(t.End-o.End) < 0.4 && t.Strikes == o.Strikes
			return same && (whole >= 2 && math.Abs(times-whole) < 0.02*whole || times > 1 && times < 1.03)
		}) {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b Tone) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

// sounding is when a tone like t started, near t and at intervals no longer than
// toneInterval, and how long it is.
func sounding(t Tone, heard [][]peak) ([]float64, float64) {
	length := (t.End - t.Start) / toneHop
	at := func(n int) bool {
		return slices.ContainsFunc(heard[n], func(p peak) bool { return math.Abs(p.hz/t.Low-1) < 0.035 })
	}
	var starts []float64
	middle := -1
	for n := 0; n < len(heard); n++ {
		if !at(n) {
			continue
		}
		first, last := n, n
		for ; n < len(heard) && n-last <= 3; n++ {
			if at(n) {
				last = n
			}
		}
		if run := float64(last - first); run >= 0.6*length-1 && run <= 1.6*length+2 {
			start := float64(first) * toneHop
			if math.Abs(start-t.Start) < 0.3 {
				middle = len(starts)
			}
			starts = append(starts, start)
		}
	}
	if middle < 0 {
		return nil, 0
	}
	from, to := middle, middle+1
	for from > 0 && starts[from]-starts[from-1] < toneInterval {
		from--
	}
	for to < len(starts) && starts[to]-starts[to-1] < toneInterval {
		to++
	}
	return starts[from:to], t.End - t.Start
}

// even is the time between starts when it stays the same, within the share loose of it.
func even(at []float64, loose float64) (float64, bool) {
	every := (at[len(at)-1] - at[0]) / float64(len(at)-1)
	for i := 1; i < len(at); i++ {
		if math.Abs(at[i]-at[i-1]-every) > loose*every {
			return 0, false
		}
	}
	return every, true
}
