package transcript

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// What differs between the world's languages in reading, searching and cutting their text.

// Spaceless is whether a character belongs to a script written without spaces between words:
// Chinese, Japanese, Thai, Lao, Khmer, Burmese and Tibetan. Korean has spaces.
func Spaceless(r rune) bool {
	return r >= 0x0e00 && (cjk(r) && r < 0xa000 || r >= 0xf900 && r <= 0xfaff || r >= 0x20000 && r <= 0x3ffff ||
		unicode.In(r, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar, unicode.Tibetan))
}

// plain are the letters that Fold writes without their accent, or as the letter people type
// for them. Marks that change the word, such as the vowels of Hindi or Thai, are not here.
var plain = func() map[rune]string {
	letters := map[rune]string{}
	for _, row := range strings.Fields(`a:àáâãäåāăąǎạảấầẩẫậắằẳẵặ ae:æ c:çćĉċč d:ďđðḍ e:èéêëēĕėęěẹẻẽếềểễệəǝ g:ĝğġģ h:ĥħḥ i:ìíîïĩīĭįıǐỉị
j:ĵ k:ķƙ l:ĺļľŀłḷ n:ñńņňŋṅṇ o:òóôõöøōŏőǒơọỏốồổỗộớờởỡợ oe:œ r:ŕŗřṛ s:śŝşšșṣſ ss:ß t:ţťŧțṭ u:ùúûüũūŭůűųǔưụủứừửữự w:ŵ
y:ýÿŷỳỵỷỹƴ z:źżžẓ b:ɓ d:ɗ α:ά ε:έ η:ή ι:ίϊΐ ο:ό υ:ύϋΰ ω:ώ σ:ς е:ё ا:أإآٱ ي:ىیئ ك:ک و:ؤ ه:ةۀہە
':’‘ʼʻ՚׳ ":“”„״ -:‐‑‒–—`) {
		to, from, _ := strings.Cut(row, ":")
		for _, r := range from {
			letters[r] = to
		}
	}
	// Hindi's and Bengali's dotted letters, for borrowed sounds, are often typed without the dot.
	for i, r := range []rune("\u0915\u0916\u0917\u091c\u0921\u0922\u092b\u092f") {
		letters[0x958+rune(i)] = string(r)
	}
	letters[0x9dc], letters[0x9dd], letters[0x9df] = "\u09a1", "\u09a2", "\u09af"
	return letters
}()

// silent is whether Fold leaves a character out: accents written on their own, the vowel
// points of Arabic and Hebrew, which most writing omits, the dot that marks borrowed sounds
// in Indian scripts, and characters that only steer how text is drawn.
func silent(r rune) bool {
	return r >= 0x300 && r <= 0x36f || r >= 0x64b && r <= 0x65f || r == 0x670 || r == 0x640 || r >= 0x591 && r <= 0x5c7 && r != 0x5be ||
		r == 0x93c || r == 0x9bc || r == 0xa3c || r == 0xad || r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e ||
		r >= 0x2060 && r <= 0x2069 || r == 0xfeff
}

// Fold is text as a search compares it: without case, accents, full-width forms or other
// scripts' digits, and without the spaces beside scripts that don't use them, so that
// "cafe" finds "café" and a phrase is found across the cut between two captions.
func Fold(text string) string {
	text = strings.ToLower(text)
	if strings.IndexFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last, space := rune(0), false
	for _, r := range text {
		if silent(r) {
			continue
		}
		if rustle.IsSpace(r) {
			space = true
			continue
		}
		if r >= 0xff01 && r <= 0xff5e {
			r = unicode.ToLower(r - 0xfee0)
		}
		if space && !Spaceless(last) && !Spaceless(r) {
			b.WriteByte(' ')
		}
		last, space = r, false
		if to, ok := plain[r]; ok {
			b.WriteString(to)
		} else if n, ok := decimal(r); ok {
			b.WriteByte(n)
		} else {
			b.WriteRune(r)
		}
	}
	if space && !Spaceless(last) {
		b.WriteByte(' ')
	}
	return b.String()
}

// decimal is a digit of any script as an ASCII one. Unicode lays each script's out from 0
// to 9 in a row.
func decimal(r rune) (byte, bool) {
	if r < 0x660 || r >= 0x10000 || !unicode.Is(unicode.Nd, r) {
		return 0, false
	}
	for _, t := range unicode.Nd.R16 {
		if r <= rune(t.Hi) {
			return '0' + byte((r-rune(t.Lo))%10), true
		}
	}
	return 0, false
}

// inEnglish is whether sentences are in English, by its commonest words. "um" is a filler
// there, but "a" in Portuguese and "around" in German; and saying a word twice is a stumble
// there, but in Indonesian, Hindi or Turkish it is grammar.
func inEnglish(units []Cue) bool {
	common, all := 0, 0
	for _, u := range units {
		for _, w := range strings.Fields(asciiLower(u.Text)) {
			all++
			switch strings.Trim(w, ".,!?") {
			case "the", "and", "of", "to", "is", "that", "it", "you", "this", "was", "what", "with", "for", "i'm", "it's", "we", "they", "are", "have", "my":
				common++
			}
		}
	}
	return common*8 >= all
}

// Primary is the language of a tag: "en" for "en-US". Languages with two codes get one, so
// that YouTube's "iw" is the "he" an agent asks for.
func Primary(code string) string {
	code, _, _ = strings.Cut(code, "-")
	code, _, _ = strings.Cut(code, "_")
	code = strings.ToLower(code)
	switch code {
	case "iw":
		return "he"
	case "in":
		return "id"
	case "ji":
		return "yi"
	case "jw":
		return "jv"
	case "tl":
		return "fil"
	case "nb":
		return "no"
	case "mo":
		return "ro"
	case "cmn":
		return "zh"
	}
	return code
}

// traditional is whether a Chinese tag means traditional characters.
func traditional(code string) bool {
	code = strings.ToLower(code)
	for _, part := range []string{"hant", "tw", "hk", "mo"} {
		if strings.Contains(code, part) {
			return true
		}
	}
	return false
}
