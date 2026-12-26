package acoustics

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Sound is a recognised sound with what was measured about it.
type Sound struct {
	Label      string
	Start, End float64
	// Guess marks a label the recogniser isn't sure of.
	Guess bool
	// Strikes is how many times it struck, and Every the seconds between when they are even.
	Strikes int
	Every   float64
	// Place is "left", "right" and so on, or empty for the middle or unknown.
	Place string
	// Hz is a steady pitch, 0 when there is none.
	Hz float64
	// Pitch says more than Hz does, when there is more to say: "rising 180-4000Hz".
	Pitch string
}

// Describe measures one recognised sound. The strikes are the audio's, from Strikes; the
// start moves to the strike that began the sound when there is one within 80 ms.
func (a *Audio) Describe(label string, start, end float64, strikes []Strike) Sound {
	s := Sound{Label: label, Start: start, End: end}
	s.Start, _ = Attack(strikes, start, 0.08)
	var within []Strike
	for _, k := range strikes {
		if k.At >= s.Start-0.01 && k.At < end {
			within = append(within, k)
		}
	}
	// Otherwise the count describes the sound only when nearly every strike is of one kind,
	// and none seems to be missing: a gap near twice the others is a strike that went unheard.
	if n, every := a.steady(within, s.Start, end); n > 0 {
		s.Strikes, s.Every = n, every
	} else if groups := a.Repeats(within); len(groups) == 1 && len(groups[0].At) >= 2 && 10*len(groups[0].At) >= 9*len(within) && !gapped(groups[0].At) {
		s.Strikes, s.Every = len(groups[0].At), groups[0].Every
	}
	if p, ok := a.Place(s.Start, end); ok {
		s.Place = placeName(p)
	}
	if hz, ok := a.Pitch(s.Start, end); ok {
		s.Hz = hz
	}
	return s
}

// steady counts a sound that strikes at an even pace from start to end, as beeps and knocks
// do, while other sounds play over it. The strike that began the sound is the pattern: at
// each step of the pace there must be another strike, or the pattern's own spectrum newly
// sounding, since music can hide an attack. The run has to fill the event, three or more in a
// row; 0 when none does, because a wrong count is worse than no count.
func (a *Audio) steady(strikes []Strike, start, end float64) (count int, every float64) {
	if len(strikes) < 2 || strikes[0].At > start+0.1 {
		return 0, 0
	}
	x := a.mono()
	first := strikes[0].At
	pattern := fingerprint(x, a.Rate, first)
	if pattern == nil {
		return 0, 0
	}
	like := func(at float64) bool {
		for _, off := range []float64{0, -0.004, 0.004} {
			if p := fingerprint(x, a.Rate, at+off); p != nil && alike(p, pattern) > 0.8 {
				return true
			}
		}
		return false
	}
	run := func(pace float64) (int, float64, bool) {
		n, last, matched := 1, first, 0
		for last+0.96*pace < end {
			at, struck := Attack(strikes, last+pace, 0.04*pace)
			same := like(at)
			if !struck && !same {
				break
			}
			if same {
				matched++
			}
			n, last = n+1, at
			pace = (last - first) / float64(n-1)
		}
		// Most must sound like the first, or it is another sound's rhythm.
		return n, pace, (n >= 4 && 3*matched >= 2*(n-1) || n == 3 && matched == 2) && last+1.5*pace > end
	}
	for _, s := range strikes[1:] {
		for _, steps := range []float64{1, 2, 3} {
			// Nobody hears a rhythm in what comes back after ten seconds.
			if pace := (s.At - first) / steps; pace >= 0.12 && pace <= min(10, (end-start)/2) {
				if n, exact, ok := run(pace); ok && n > count {
					count, every = n, exact
				}
			}
		}
	}
	return count, every
}

// gapped is whether some strikes are 1.7 times as far apart as others.
func gapped(at []float64) bool {
	low, high := math.Inf(1), 0.0
	for i := 1; i < len(at); i++ {
		low, high = min(low, at[i]-at[i-1]), max(high, at[i]-at[i-1])
	}
	return high > 1.7*low
}

func placeName(p float64) string {
	switch {
	case p < -0.6:
		return "left"
	case p < -0.2:
		return "half left"
	case p > 0.6:
		return "right"
	case p > 0.2:
		return "half right"
	}
	return ""
}

// Timeline writes sounds for a model to read: a line for each kind of sound, in the order
// they are first heard, with every time it was heard. Sounds that overlap are lines whose
// times overlap, which needs no other notation:
//
//	music 0:01-1:58
//	man speaking 0:05.5-0:09.2, 0:12-0:31
//	dog barking 0:12.04-0:14.9 x5 every 0.6s left, 0:41.3 right
//	beep 0:20.11-0:20.4 1000Hz; glass breaking? 0:33.02
//
// A question mark is a guess. Starts carry hundredths under a minute's worth of sounds and
// tenths otherwise.
func Timeline(sounds []Sound) string {
	sounds = slices.Clone(sounds)
	slices.SortStableFunc(sounds, func(a, b Sound) int { return cmp.Compare(a.Start, b.Start) })
	var order []string
	lines := map[string]*strings.Builder{}
	for _, s := range sounds {
		name := s.Label
		if s.Guess {
			name += "?"
		}
		b := lines[name]
		if b == nil {
			b = &strings.Builder{}
			b.WriteString(name + " ")
			lines[name] = b
			order = append(order, name)
		} else {
			b.WriteString(", ")
		}
		b.WriteString(span(s.Start, s.End))
		if s.Strikes > 1 {
			fmt.Fprintf(b, " x%d", s.Strikes)
			if s.Every > 0 {
				fmt.Fprintf(b, " every %.2gs", s.Every)
			}
		}
		if s.Pitch != "" {
			b.WriteString(" " + s.Pitch)
		} else if s.Hz > 0 {
			fmt.Fprintf(b, " %.0fHz", s.Hz)
		}
		if s.Place != "" {
			b.WriteString(" " + s.Place)
		}
	}
	out := make([]string, len(order))
	for i, name := range order {
		out[i] = lines[name].String()
	}
	return strings.Join(out, "\n")
}

// span writes starts to the hundredth, for lining sounds up with frames, and ends to a tenth;
// long sounds to the second, which is all their edges mean.
func span(start, end float64) string {
	switch length := end - start; {
	case length < 0.5:
		return clock(start, 100)
	case length < 10:
		return clock(start, 100) + "-" + clock(end, 10)
	}
	return clock(start, 1) + "-" + clock(end, 1)
}

func clock(t float64, parts int) string {
	n := int(math.Round(t * float64(parts)))
	text := fmt.Sprintf("%d:%02d", n/parts/60, n/parts%60)
	switch parts {
	case 10:
		text += fmt.Sprintf(".%d", n%10)
	case 100:
		text += fmt.Sprintf(".%02d", n%100)
	}
	return text
}
