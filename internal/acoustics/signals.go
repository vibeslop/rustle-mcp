package acoustics

import (
	"math"
	"slices"
	"strings"
)

// Signal is a message made of tones, read.
type Signal struct {
	Start, End float64
	Text       string
}

// A Goertzel filter needs the preceding two values for each new one.
// Run four independent filters together, either four different pitches
// (phone keys, hop=0) or four successive windows of one pitch (Morse).
func toneEnergies(x []float32, size, hop int, twice [4]float64) [4]float64 {
	var one, two [4]float64
	a, b, c, d := x[:size], x[hop:][:size], x[2*hop:][:size], x[3*hop:][:size]
	for i, v := range a {
		one[0], two[0] = float64(v)+float64(twice[0]*one[0])-two[0], one[0]
		one[1], two[1] = float64(b[i])+float64(twice[1]*one[1])-two[1], one[1]
		one[2], two[2] = float64(c[i])+float64(twice[2]*one[2])-two[2], one[2]
		one[3], two[3] = float64(d[i])+float64(twice[3]*one[3])-two[3], one[3]
	}
	var power [4]float64
	for i, y := range one {
		z := two[i]
		power[i] = 2 * (y*y + z*z - float64(twice[i]*y)*z) / float64(size)
	}
	return power
}

func coefficient(hz float64, rate int) float64 { return 2 * math.Cos(2*math.Pi*hz/float64(rate)) }

// Keys reads the phone keys pressed: each sounds two of eight pitches that no voice or
// instrument sounds together.
func (a *Audio) Keys() []Signal {
	low, high := [4]float64{697, 770, 852, 941}, [4]float64{1209, 1336, 1477, 1633}
	for i := range low {
		low[i] = coefficient(low[i], a.Rate)
		high[i] = coefficient(high[i], a.Rate)
	}
	const names = "123A456B789C*0#D"
	x := a.mono()
	size, hop := a.Rate*30/1000, a.Rate/100
	key := func(x []float32) int {
		loud := 0.0
		for _, v := range x {
			loud += float64(v) * float64(v)
		}
		if decibels(loud/float64(len(x))) < toneFaint {
			return -1
		}
		best := func(of [4]float64) (int, float64) {
			which, most := 0, 0.0
			for i, energy := range toneEnergies(x, len(x), 0, of) {
				if s := energy / loud; s > most {
					which, most = i, s
				}
			}
			return which, most
		}
		row, p := best(low)
		if p < 0.15 {
			return -1
		}
		column, q := best(high)
		if q < 0.15 || p+q < 0.75 {
			return -1
		}
		return row*4 + column
	}
	var out []Signal
	held, since, ended := -1, 0, 0
	close := func() {
		// The standard asks for 40 ms; shorter ones are chance.
		if from, to := float64(since)*0.01, float64(ended)*0.01+0.03; held >= 0 && ended-since >= 2 {
			if n := len(out); n > 0 && from-out[n-1].End < toneInterval {
				out[n-1].Text, out[n-1].End = out[n-1].Text+names[held:held+1], to
			} else {
				out = append(out, Signal{from, to, names[held : held+1]})
			}
		}
		held = -1
	}
	for n := 0; n*hop+size <= len(x); n++ {
		k := key(x[n*hop : n*hop+size])
		if k != held {
			close()
			held, since = k, n
		}
		ended = n
	}
	close()
	return slices.DeleteFunc(out, func(s Signal) bool { return len(s.Text) < 3 })
}

// SOS is sent without the pauses between its letters.
const morse = "A:.- B:-... C:-.-. D:-.. E:. F:..-. G:--. H:.... I:.. J:.--- K:-.- L:.-.. M:-- N:-. O:--- P:.--. Q:--.- R:.-. S:... T:- U:..- V:...- W:.-- X:-..- Y:-.-- Z:--.. " +
	"0:----- 1:.---- 2:..--- 3:...-- 4:....- 5:..... 6:-.... 7:--... 8:---.. 9:----. .:.-.-.- ,:--..-- ?:..--.. /:-..-. =:-...- SOS:...---..."

// letter is what a run of dots and dashes says, or "".
func letter(marks string) string {
	for _, l := range strings.Fields(morse) {
		if name, code, _ := strings.Cut(l, ":"); code == marks {
			return name
		}
	}
	return ""
}

// Morse reads Morse code: one pitch going on and off, for either one or three units.
func (a *Audio) Morse() []Signal {
	_, heard := a.lines()
	// The pitches heard most often and clearly are where one may be.
	counts := map[int]int{}
	for _, now := range heard {
		for _, p := range now {
			if p.above > 25 {
				counts[int(math.Round(p.hz/20))]++
			}
		}
	}
	var out []Signal
	for range 3 {
		best := 0
		for k, n := range counts {
			if n > counts[best] || n == counts[best] && k < best {
				best = k
			}
		}
		// Five marks of a fast sender take 0.4 s.
		if counts[best] < 20 {
			break
		}
		for k := best - 2; k <= best+2; k++ {
			delete(counts, k)
		}
		if s, ok := a.keyed(float64(best) * 20); ok {
			out = append(out, s)
		}
	}
	return out
}

// keyed reads the Morse code sent at a pitch, if that is what sounds there.
func (a *Audio) keyed(hz float64) (Signal, bool) {
	x := a.mono()
	size, hop := a.Rate*20/1000, a.Rate/200
	level := make([]float64, 0, len(x)/hop+1)
	twice := coefficient(hz, a.Rate)
	for at := 0; at+size <= len(x); {
		stride, count := hop, 4
		if at+size+3*hop > len(x) {
			stride, count = 0, 1
		}
		power := toneEnergies(x[at:], size, stride, [4]float64{twice, twice, twice, twice})
		for _, v := range power[:count] {
			level = append(level, v/float64(size))
		}
		at += count * hop
	}
	if len(level) == 0 {
		return Signal{}, false
	}
	sortedLevel := slices.Clone(level)
	slices.Sort(sortedLevel)
	loud := sortedLevel[len(level)-1-len(level)/50]
	type mark struct{ from, to int }
	var marks []mark
	for i := 0; i < len(level); i++ {
		if level[i] < loud/4 {
			continue
		}
		from := i
		for ; i < len(level) && level[i] >= loud/4; i++ {
		}
		if i-from >= 4 {
			marks = append(marks, mark{from, i})
		}
	}
	if len(marks) < 6 {
		return Signal{}, false
	}
	lengths := make([]float64, len(marks))
	for i, m := range marks {
		lengths[i] = float64(m.to - m.from)
	}
	sorted := slices.Sorted(slices.Values(lengths))
	// Dots and dashes part where the next longer one is longest by comparison.
	split, step := 0, 0.0
	for i := 1; i < len(sorted); i++ {
		if r := sorted[i] / sorted[i-1]; r > step {
			split, step = i, r
		}
	}
	dot, dash := sorted[split/2], sorted[split+(len(sorted)-split)/2]
	if step < 1.6 || dash < 2.2*dot || dash > 4.5*dot || sorted[split-1] > 1.5*sorted[0] || sorted[len(sorted)-1] > 1.5*sorted[split] {
		return Signal{}, false
	}
	var text, run strings.Builder
	letters, unread := 0, 0
	end := func() {
		letters++
		if l := letter(run.String()); l != "" {
			text.WriteString(l)
		} else {
			text.WriteString("?")
			unread++
		}
		run.Reset()
	}
	for i, m := range marks {
		if i > 0 {
			// Each unit of a pause: one within a letter, three between letters, seven between words.
			switch pause := float64(m.from-marks[i-1].to) / dot; {
			case pause > 5:
				end()
				text.WriteString(" ")
			case pause > 2:
				end()
			}
		}
		if lengths[i] > dot*1.6 {
			run.WriteString("-")
		} else {
			run.WriteString(".")
		}
	}
	end()
	if text.Len() < 2 || 4*unread > letters {
		return Signal{}, false
	}
	return Signal{float64(marks[0].from) * 0.005, float64(marks[len(marks)-1].to) * 0.005, text.String()}, true
}
