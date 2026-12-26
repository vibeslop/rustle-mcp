package hearing

import (
	"context"
	"math"
	"runtime"
	"slices"
	"sync"
)

// Word is a run of letters as they were heard, not a word of any language: see letters.go.
type Word struct {
	Start, End float64
	Text       string
	// Sure is the mean of how sure the model was of each letter, from 0 to 1.
	Sure float64
}

const (
	// talking is the frame-level model's score at which a step is taken for speech or song,
	// and talkingEdge what keeps it going. Low, since a missed word is lost and a stretch
	// without any gives no letters.
	talking, talkingEdge = 0.2, 0.08
	// talkingBridge is the longest pause, and talkingPad the sound around speech, that is
	// listened to with it.
	talkingBridge, talkingPad = 1.0, 0.3
	// A stretch of speech is cut in its quietest moment between these lengths. The model
	// learned from clips of up to 16 s.
	pieceShortest, pieceLongest = 6.0, 14.0
	// heldRows is how long a piece's last moment is held after it. Many clips the model
	// learned from end in the middle of a word, so it gives up on a word near the end of one:
	// "sevenf" for "seven four". With two seconds to come, it finishes them.
	heldRows = 200
)

// Write puts down the speech and song in pcm (mono, Rate) as it sounds, in words with their
// times. fine is what Steps made of it, or nil.
func Write(ctx context.Context, pcm []float32, fine [][]float32, workers int) ([]Word, error) {
	level := levels(pcm)
	if len(pcm) == 0 || slices.Max(level) < silentBelow {
		return nil, ctx.Err()
	}
	if workers <= 0 {
		workers = max(1, runtime.GOMAXPROCS(0)*3/4)
	}
	if fine == nil {
		var err error
		if fine, err = stepwise(ctx, pcm, level, workers); err != nil {
			return nil, err
		}
	}
	pieces := cut(spoken(fine), level)
	audio := make([][]float32, 0, len(pieces))
	for _, p := range pieces {
		audio = append(audio, pcm[int(p.Start*Rate):min(int(p.End*Rate), len(pcm))])
	}
	var words []Word
	// A few minutes at a time, so that memory stays the same however long the audio is.
	const together = 16
	for first := 0; first < len(audio); first += together {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		last := min(len(audio), first+together)
		for i, scores := range lettersLoaded().scores(audio[first:last], heldRows, workers) {
			words = append(words, wordsOf(scores, pieces[first+i])...)
		}
	}
	return words, nil
}

// voices are the labels of the frame-level model that carry words.
var voices = sync.OnceValue(func() (labels []int) {
	for _, s := range soundTable() {
		if slices.Contains([]string{"speech", "whispering", "shouting", "singing", "children playing"}, s.name) {
			labels = append(labels, s.fine...)
		}
	}
	return labels
})

// spoken is where somebody talks or sings.
func spoken(fine [][]float32) []Span {
	var out []Span
	on, first := false, 0
	end := float64(len(fine)) * fineSeconds
	add := func(last int) {
		s := Span{max(0, float64(first)*fineSeconds-talkingPad), min(end, float64(last)*fineSeconds+talkingPad)}
		if k := len(out) - 1; k >= 0 && s.Start-out[k].End < talkingBridge-2*talkingPad {
			out[k].End = s.End
			return
		}
		out = append(out, s)
	}
	for t, row := range fine {
		best := float32(0)
		for _, label := range voices() {
			best = max(best, row[label])
		}
		switch {
		case !on && best >= talking:
			on, first = true, t
			// Back to where it began to be heard.
			for first > 0 && slices.ContainsFunc(voices(), func(label int) bool { return fine[first-1][label] >= talkingEdge }) {
				first--
			}
		case on && best < talkingEdge:
			on = false
			add(t)
		}
	}
	if on {
		add(len(fine))
	}
	return out
}

// cut splits long stretches where they are quietest over 0.2 s.
func cut(spans []Span, level []float64) []Span {
	var out []Span
	for _, s := range spans {
		for s.End-s.Start > pieceLongest {
			best, at := math.Inf(1), s.Start+pieceLongest
			for i := int((s.Start + pieceShortest) / levelStep); i < int((s.Start+pieceLongest)/levelStep) && i+10 < len(level); i++ {
				if loud := slices.Max(level[max(0, i-10) : i+10]); loud < best {
					best, at = loud, float64(i)*levelStep
				}
			}
			out = append(out, Span{s.Start, at})
			s.Start = at
		}
		// Too short to hold a syllable.
		if s.End-s.Start >= 0.2 {
			out = append(out, s)
		}
	}
	return out
}

// wordsOf reads the likeliest letter at every step. One letter often holds for several
// steps; the same letter twice has a step of none between.
func wordsOf(scores []float32, piece Span) []Word {
	var words []Word
	var text []rune
	var word Word
	sure, count := 0.0, 0
	finish := func() {
		if count > 0 {
			word.Text, word.Sure = string(text), sure/float64(count)
			words = append(words, word)
		}
		text, sure, count = text[:0], 0, 0
	}
	before := 0
	for t := range len(scores) / len(alphabet) {
		row := scores[t*len(alphabet):][:len(alphabet)]
		best, total := 0, 0.0
		for i, v := range row {
			if v > row[best] {
				best = i
			}
		}
		for _, v := range row {
			total += float64(exp(v - row[best]))
		}
		if best == before {
			continue
		}
		before = best
		switch letter := alphabet[best]; letter {
		case 0:
		case ' ':
			finish()
		default:
			at := min(piece.Start+float64(t)*stepSeconds, piece.End-stepSeconds)
			if count == 0 {
				word = Word{Start: at}
			}
			word.End = at + stepSeconds
			sure += 1 / total
			count++
			if last := len(text) - 1; last >= 0 {
				if whole, ok := composed()[[2]rune{text[last], letter}]; ok {
					text[last] = whole
					continue
				}
			}
			text = append(text, letter)
		}
	}
	finish()
	return words
}

// compositions are the letters with marks that Unicode has a character for, each after the
// letter and the mark it is made of. The model writes the parts; one character costs the
// reader fewer tokens.
const compositions = "" +
	"a\u0323ạa\u0300àa\u0301áa\u0302âa\u0303ãa\u0304āa\u0306ăa\u0309ảa\u030cǎ" +
	"b\u0323ḅc\u0301ćc\u0302ĉc\u030cčd\u0323ḍd\u030cďe\u0323ẹe\u0300èe\u0301é" +
	"e\u0302êe\u0303ẽe\u0304ēe\u0306ĕe\u0309ẻe\u030cěg\u0301ǵg\u0302ĝg\u0304ḡ" +
	"g\u0306ğg\u030cǧh\u0323ḥh\u0302ĥh\u030cȟi\u0323ịi\u0300ìi\u0301íi\u0302î" +
	"i\u0303ĩi\u0304īi\u0306ĭi\u0309ỉi\u030cǐj\u0302ĵj\u030cǰk\u0323ḳk\u0301ḱ" +
	"k\u030cǩl\u0323ḷl\u0301ĺl\u030cľm\u0323ṃm\u0301ḿn\u0323ṇn\u0300ǹn\u0301ń" +
	"n\u0303ñn\u030cňo\u0323ọo\u031bơo\u0300òo\u0301óo\u0302ôo\u0303õo\u0304ō" +
	"o\u0306ŏo\u0309ỏo\u030cǒp\u0301ṕr\u0323ṛr\u0301ŕr\u030cřs\u0323ṣs\u0301ś" +
	"s\u0302ŝs\u030cšt\u0323ṭt\u030cťu\u0323ụu\u031bưu\u0300ùu\u0301úu\u0302û" +
	"u\u0303ũu\u0304ūu\u0306ŭu\u0309ủu\u030cǔv\u0323ṿv\u0303ṽw\u0323ẉw\u0300ẁ" +
	"w\u0301ẃw\u0302ŵy\u0323ỵy\u0300ỳy\u0301ýy\u0302ŷy\u0303ỹy\u0304ȳy\u0309ỷ" +
	"z\u0323ẓz\u0301źz\u0302ẑz\u030cžâ\u0323ậâ\u0300ầâ\u0301ấâ\u0303ẫâ\u0309ẩ" +
	"ê\u0323ệê\u0300ềê\u0301ếê\u0303ễê\u0309ểò\u031bờó\u031bớô\u0323ộô\u0300ồ" +
	"ô\u0301ốô\u0303ỗô\u0309ổõ\u031bỡõ\u0301ṍõ\u0304ȭù\u031bừú\u031bứă\u0323ặ" +
	"ă\u0300ằă\u0301ắă\u0303ẵă\u0309ẳē\u0300ḕē\u0301ḗō\u0300ṑō\u0301ṓũ\u031bữ" +
	"ũ\u0301ṹơ\u0323ợơ\u0300ờơ\u0301ớơ\u0303ỡơ\u0309ởư\u0323ựư\u0300ừư\u0301ứ" +
	"ư\u0303ữư\u0309ửḷ\u0304ḹṛ\u0304ṝạ\u0302ậạ\u0306ặẹ\u0302ệọ\u031bợọ\u0302ộ" +
	"ỏ\u031bởụ\u031bựủ\u031bử"

var composed = sync.OnceValue(func() map[[2]rune]rune {
	made := map[[2]rune]rune{}
	parts := []rune(compositions)
	for i := 0; i+2 < len(parts); i += 3 {
		made[[2]rune{parts[i], parts[i+1]}] = parts[i+2]
	}
	return made
})
