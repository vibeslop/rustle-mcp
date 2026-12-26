package transcript

import (
	"slices"
	"strings"
)

// Speech written down by ear has a word's sounds and not its spelling, so what an agent
// searches for is compared by sound: both are taken down to rough sounds, and the stretch of
// speech that differs least from the query is where it was said.

// rough is a sound, with those that languages and models mix up written alike: v for any
// vowel, and lower and upper case for a consonant without and with the voice.
var roughly = map[string]string{
	"sch": "c", "tch": "c", "sh": "c", "ch": "c", "zh": "C", "ph": "f", "th": "t", "ck": "k", "wh": "w", "qu": "kw", "kn": "n",
	"b": "P", "p": "p", "d": "T", "t": "t", "g": "K", "k": "k", "q": "k", "v": "F", "f": "f", "z": "S", "s": "s", "j": "C", "x": "ks",
	"m": "m", "n": "n", "l": "l", "r": "r", "h": "h", "w": "w", "y": "y", "c": "k",
	"a": "v", "e": "v", "i": "v", "o": "v", "u": "v",
}

// sounds writes text in rough sounds, without the spaces, which speech doesn't have. starts
// is where its words begin.
func sounds(text string) (out []byte, starts []bool) {
	for _, word := range strings.Fields(Fold(text)) {
		letters := []rune(word)
		// An e that ends a word is mostly silent as spelled, and near nothing as heard.
		if n := len(letters); n > 3 && letters[n-1] == 'e' {
			letters = letters[:n-1]
		}
		begin := true
		for i := 0; i < len(letters); {
			said, size := "", 1
			for n := min(3, len(letters)-i); n > 0 && said == ""; n-- {
				said, size = roughly[string(letters[i:i+n])], n
			}
			if letters[i] == 'c' && size == 1 && i+1 < len(letters) && strings.ContainsRune("eiy", letters[i+1]) {
				said = "s"
			}
			for _, b := range []byte(said) {
				if len(out) == 0 || out[len(out)-1] != b || begin {
					out, starts = append(out, b), append(starts, begin)
					begin = false
				}
			}
			i += size
		}
	}
	return out, starts
}

// weak sounds come and go between spelling and speech.
func weak(b byte) bool { return strings.IndexByte("vhwy", b) >= 0 }

func gone(b byte) float64 {
	if weak(b) {
		return 0.3
	}
	return 1
}

func swapped(a, b byte) float64 {
	switch {
	case a == b:
		return 0
	case a|32 == b|32: // only the voice differs
		return 0.3
	case weak(a) && weak(b):
		return 0.3
	case strings.IndexByte("scSC", a) >= 0 && strings.IndexByte("scSC", b) >= 0:
		return 0.5
	}
	return 1
}

// apart is how much the closest stretch of text differs from query.
func apart(query, text []byte, starts []bool) float64 {
	row := make([]float64, len(query)+1)
	for i, b := range query {
		row[i+1] = row[i] + gone(b)
	}
	best := row[len(query)]
	for k, b := range text {
		// It may begin anywhere, but a short query inside another word is chance.
		before := row[0]
		if row[0] = 0.4; k+1 >= len(starts) || starts[k+1] {
			row[0] = 0
		}
		if k == 0 {
			before = 0
		}
		for i, a := range query {
			next := min(before+swapped(a, b), row[i+1]+gone(b), row[i]+gone(a))
			before, row[i+1] = row[i+1], next
		}
		best = min(best, row[len(query)])
	}
	return best
}

// mostAlike is how many stretches of speech a query by sound returns at most.
const mostAlike = 5

// Alike finds the units with something that sounds like any `a|b` alternative, the closest
// ones, laid out as Matches does.
func Alike(units []Paragraph, query string, budget int) (found []Match, count int, notes []string) {
	type hit struct {
		unit int
		off  float64 // for each strong sound of the query
	}
	var hits []hit
	for i, u := range units {
		text, starts := sounds(u.Text)
		best := 1.0
		for _, term := range strings.Split(query, "|") {
			wanted, _ := sounds(term)
			strong := 0
			for _, b := range wanted {
				if !weak(b) {
					strong++
				}
			}
			if strong < 2 {
				continue // too little to tell from anything else
			}
			// Two sounds must be right; more of them may have one in four wrong.
			if off := apart(wanted, text, starts); off <= max(0.35, float64(strong)*0.25) {
				best = min(best, off/float64(strong))
			}
		}
		if best < 1 {
			hits = append(hits, hit{i, best})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		switch {
		case a.off < b.off:
			return -1
		case a.off > b.off:
			return 1
		}
		return 0
	})
	// Where something sounds just like it, what is only a little like it is chance.
	for i, h := range hits {
		if i == mostAlike || h.off > hits[0].off+0.12 {
			hits = hits[:i]
			break
		}
	}
	at := make([]int, len(hits))
	for i, h := range hits {
		at[i] = h.unit
	}
	slices.Sort(at)
	return around(units, at, budget)
}
