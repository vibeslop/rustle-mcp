package hearing

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
)

var (
	//go:embed weights/fine-labels.txt
	fineLabelFile string
	//go:embed weights/labels.txt
	labelFile string
	//go:embed weights/sounds.txt
	soundFile string
)

// sound is something Rustle reports, from every answer the model has for it.
type sound struct {
	name    string
	members []member
	fine    []int
	// A kind with many labels needs its own thresholds for their combined score.
	any member
	// vaguer are the sounds this one makes redundant: a bark is also an animal.
	vaguer []int
}

type member struct {
	// answer is its place among the model's: AudioSet's labels, then the names.
	answer int
	// name is what an event led by this answer is called; "" keeps the sound's name.
	name string
	// Thresholds for tentative and confident detections of this label.
	guess, sure float32
	// finer is the threshold for reporting a more specific name.
	finer float32
}

var soundTable = sync.OnceValue(func() []sound {
	fine := strings.Split(strings.TrimSpace(fineLabelFile), "\n")
	labels := strings.Split(strings.TrimSpace(labelFile), "\n")
	var table []sound
	var vaguer [][]string
	index := map[string]int{}
	for line := range strings.Lines(soundFile) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		name, rest, _ := strings.Cut(line, ":")
		members, redundant, _ := strings.Cut(rest, "|")
		s := sound{name: name, any: member{guess: never, sure: never}}
		for _, entry := range strings.Split(members, ",") {
			label, shown, named := strings.Cut(strings.TrimSpace(entry), "=")
			if !named {
				shown = strings.ToLower(label)
			}
			if shown == "-" || shown == name {
				shown = ""
			}
			if at := slices.Index(fine, label); at >= 0 {
				s.fine = append(s.fine, at)
			}
			if at := slices.Index(labels, label); at >= 0 {
				s.members = append(s.members, member{at, shown, never, never, never})
			}
		}
		index[name] = len(table)
		table = append(table, s)
		vaguer = append(vaguer, strings.Split(redundant, ","))
	}
	for i, names := range vaguer {
		for _, name := range names {
			if name = strings.TrimSpace(name); name != "" {
				if at, ok := index[name]; ok {
					table[i].vaguer = append(table[i].vaguer, at)
				}
			}
		}
	}
	readBars(table)
	return table
})
