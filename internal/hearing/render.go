package hearing

import (
	"fmt"
	"math"
	"strings"
)

// maxHits is how many sudden sounds are listed one by one; beyond that, a count says more.
const maxHits = 12

// String is the report as an agent reads it, a line for the sounds and one for what was
// measured:
//
//	[0:12.4 dog barking] [0:14-0:31 music: piano] [0:33 glass breaking?]
//	silent 0:40-0:44; 12 dB louder from 0:51; sudden sounds at 0:12.4, 0:33.1
//
// A question mark is a guess.
func (r *Report) String() string {
	var b strings.Builder
	for i := 0; i < len(r.Events); {
		// Sounds with the same times share one pair of brackets.
		times := r.span(r.Events[i].Start, r.Events[i].End)
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("[" + times + " ")
		for first := i; i < len(r.Events) && r.span(r.Events[i].Start, r.Events[i].End) == times; i++ {
			if i > first {
				b.WriteString(", ")
			}
			b.WriteString(r.Events[i].label())
		}
		b.WriteByte(']')
	}
	if r.Dropped > 0 {
		fmt.Fprintf(&b, " (%d fainter guesses left out)", r.Dropped)
	}
	if facts := r.facts(); facts != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(facts)
	}
	return b.String()
}

func (e *Event) label() string {
	text := e.Sound
	if len(e.Details) > 0 {
		text += ": " + strings.Join(e.Details, "/")
	}
	if !e.Likely {
		text += "?"
	}
	return text
}

func (r *Report) facts() string {
	if r.Peak < silentBelow {
		return "silent throughout"
	}
	var facts []string
	if len(r.Silences) > 0 {
		var spans []string
		for _, s := range r.Silences {
			spans = append(spans, clock(s.Start)+"-"+clock(s.End))
		}
		facts = append(facts, "silent "+strings.Join(spans, ", "))
	}
	for _, s := range r.Steps {
		word := "louder"
		if s.To < s.From {
			word = "quieter"
		}
		facts = append(facts, fmt.Sprintf("%.0f dB %s from %s", math.Abs(s.To-s.From), word, clock(s.At)))
	}
	var hits []Hit
	for _, h := range r.Hits {
		if !r.explains(h) {
			hits = append(hits, h)
		}
	}
	switch n := len(hits); {
	case n > maxHits:
		facts = append(facts, fmt.Sprintf("%d sudden sounds", n))
	case n > 0:
		var at []string
		for _, h := range hits {
			at = append(at, tenths(h.At))
		}
		facts = append(facts, "sudden sounds at "+strings.Join(at, ", "))
	}
	return strings.Join(facts, "; ")
}

// explains is whether an event already says what h is: words and beats are full of sudden
// sounds, and most events begin with one.
func (r *Report) explains(h Hit) bool {
	for _, e := range r.Events {
		inside := h.At >= e.Start-0.1 && h.At <= e.End
		if inside && (e.Sound == "speech" || e.Sound == "music") || math.Abs(h.At-e.Start) < 0.3 {
			return true
		}
	}
	return false
}

// span is an event's times: one moment, to a tenth, when it lasts under a second.
func (r *Report) span(start, end float64) string {
	if end-start < 1 {
		return tenths(start)
	}
	return clock(start) + "-" + clock(end)
}

func clock(t float64) string {
	s := int(math.Round(t))
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func tenths(t float64) string {
	n := int(math.Round(t * 10))
	return fmt.Sprintf("%d:%02d.%d", n/600, n/10%60, n%10)
}
