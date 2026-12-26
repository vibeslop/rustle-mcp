package hearing

import (
	_ "embed"
	"slices"
	"strconv"
	"strings"
	"sync"
)

//go:embed weights/master-names.txt
var nameList string

//go:embed weights/bars.txt
var barList string

//go:embed weights/kinds.bin
var kindFile []byte

// The classifier combines label and name scores into one score per kind of sound.
var kinds = sync.OnceValue(func() *linear {
	r := tensors{file: kindFile}
	layer := r.linear(len(soundTable()), answers)
	return &layer
})

// never is a bar no score reaches.
const never = 9

// weigh puts a score of up to most on the scale all answers share: 0 at nothing, 1 at guess,
// 2 at sure, 3 at most.
func (m *member) weigh(score, most float32) float32 {
	switch {
	case m.guess == never && m.sure == never:
		return 0
	case score >= m.sure:
		return 2 + (score-m.sure)/(most-m.sure)
	case score >= m.guess:
		return 1 + (score-m.guess)/max(min(m.sure, most)-m.guess, 1e-6)
	}
	return score / min(m.guess, m.sure)
}

// readBars reads every answer's bars, in the model's order; a kind of "label" is AudioSet's.
func readBars(table []sound) {
	labels, answer := strings.Split(strings.TrimSpace(labelFile), "\n"), map[string]int{}
	for i, l := range labels {
		answer[l+"|label"] = i
	}
	i := labelCount
	for line := range strings.Lines(nameList) {
		if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
			name, kind, _ := strings.Cut(line, " | ")
			answer[name+"|"+kind] = i
			i++
		}
	}
	for line := range strings.Lines(barList) {
		field := strings.Split(strings.TrimSpace(line), "|")
		bar := func(i int) float32 {
			if v, err := strconv.ParseFloat(strings.TrimSpace(field[i]), 32); err == nil {
				return float32(v)
			}
			return never
		}
		text, kind := strings.TrimSpace(field[0]), strings.TrimSpace(field[1])
		at, known := answer[text+"|"+kind]
		if !known && kind != "kind" {
			panic("hearing: no answer is called " + text)
		}
		m := member{answer: at, name: text, guess: bar(2), sure: bar(3), finer: bar(4)}
		if kind == "label" {
			for k := range table {
				for j := range table[k].members {
					if o := &table[k].members[j]; o.answer == m.answer {
						o.guess, o.sure, o.finer = m.guess, m.sure, m.finer
					}
				}
			}
			continue
		}
		if kind == "kind" {
			if at := slices.IndexFunc(table, func(s sound) bool { return s.name == text }); at >= 0 {
				table[at].any = m
			}
			continue
		}
		if text == kind {
			m.name = ""
		}
		if at := slices.IndexFunc(table, func(s sound) bool { return s.name == kind }); at >= 0 {
			table[at].members = append(table[at].members, m)
		}
	}
}

// single joins events that ended up with one name for the same moments: an engine and a
// power tool that were both the chainsaw.
func single(events []Event) []Event {
	var out []Event
	for _, e := range events {
		at := slices.IndexFunc(out, func(o Event) bool {
			return o.Sound == e.Sound && o.Kind != "music" && o.Start < e.End && e.Start < o.End
		})
		if at < 0 {
			out = append(out, e)
			continue
		}
		o := &out[at]
		o.Start, o.End = min(o.Start, e.Start), max(o.End, e.End)
		o.Confidence, o.Likely = max(o.Confidence, e.Confidence), o.Likely || e.Likely
	}
	return out
}
