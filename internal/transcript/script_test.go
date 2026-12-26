package transcript

import (
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

func TestFold(t *testing.T) {
	for _, same := range [][]string{
		{"cafe", "Café", "CAFE\u0301", "ＣＡＦＥ"},
		{"istanbul", "İstanbul", "ISTANBUL"},
		{"strasse", "Straße"},
		{"pho bo ha noi, da nang", "Phở bò Hà Nội, Đà Nẵng"},
		{"αθηνα", "Αθήνα", "ΑΘΗΝΑ"},
		{"ее", "Её"},
		{"العربيه", "العَرَبِيَّة", "العربيـة"},
		{"احمد", "أحمد"},
		{"كتاب", "کتاب"},
		{"שלום", "שָׁלוֹם"},
		{"\u091c\u093f\u0932\u093e", "\u095b\u093f\u0932\u093e", "\u091c\u093c\u093f\u0932\u093e"},
		{"2026", "٢٠٢٦", "۲۰۲۶", "२०२६", "２０２６", "๒๐๒๖"},
		{"iphoneを買う", "iPhone を 買う"},
		{"ภาษาไทย", "ภาษา ไทย"},
		{"it's", "it’s"},
	} {
		for _, text := range same[1:] {
			equal(t, Fold(text), Fold(same[0]))
		}
	}
	// Vowel signs make the word in these scripts, and spaces make words in Korean.
	for _, other := range [][2]string{{"कि", "की"}, {"มา", "มี"}, {"கல்", "கால்"}, {"사람 이", "사람이"}} {
		if Fold(other[0]) == Fold(other[1]) {
			t.Errorf("%q and %q read the same", other[0], other[1])
		}
	}
	equal(t, Fold(" two  words "), " two  words ")
}

func TestMatchesInOtherLanguages(t *testing.T) {
	units := []Paragraph{{0, 5, "El niño comió en el café."}, {5, 10, "ราคาของ ทองคำ ขึ้น"}, {10, 15, "价格 上涨了。"}, {15, 20, "قَالَ الرَّئِيسُ"}}
	for query, at := range map[string]float64{"CAFE": 0, "nino": 0, "ของทอง": 5, "价格上涨": 10, "الرئيس": 15, "missing｜价格": 10} {
		found, count, _ := Matches(units, query, 1000)
		if count != 1 || found[0].At != at {
			t.Errorf("%s: %d matches, %v", query, count, found)
		}
	}
}

func TestSentencesInOtherScripts(t *testing.T) {
	for text, want := range map[string]int{
		"यह पहला वाक्य है। यह दूसरा है।":         2,
		"یہ پہلا جملہ ہے۔ کیا یہ دوسرا ہے؟ ہاں۔": 3,
		"هل هذا سؤال؟ نعم.":                      2,
		"ይህ አንድ ነው። ይህ ሁለት ነው።":                  2,
		"Սա մեկն է։ Սա երկուսն է։":               2,
		"ပထမစာကြောင်း။ဒုတိယစာကြောင်း။":           2,
		"នេះជាប្រយោគទីមួយ។ នេះជាប្រយោគទីពីរ។":    2,
		"これは一つ目です。これは二つ目です！？本当に？":                3,
		"Er sagte „Nein.“ Dann ging er.":         2,
	} {
		got := Paragraphs([]Cue{{0, 10, text}}, 0, 12)
		if len(got) != want {
			t.Errorf("%q: %d sentences, %v", text, len(got), got)
		}
	}
}

func TestJoiningScriptsWithoutSpaces(t *testing.T) {
	join := func(texts ...string) string {
		var cues []Cue
		for i, text := range texts {
			cues = append(cues, Cue{float64(i), float64(i + 1), text})
		}
		return Paragraphs(cues, 20, 40)[0].Text
	}
	equal(t, join("สวัสดี", "ครับ", " ผมชื่อ", "แดง"), "สวัสดีครับ ผมชื่อแดง")
	equal(t, join("ខ្ញុំ", "ស្រឡាញ់"), "ខ្ញុំស្រឡាញ់")
	equal(t, join("今天", "天气"), "今天天气")
	equal(t, join("ใช้", "Python", "ได้"), "ใช้ Python ได้")
	equal(t, join("안녕", "하세요"), "안녕 하세요")
	equal(t, join("नमस्ते", "दुनिया"), "नमस्ते दुनिया")
}

func TestTermsInOtherScripts(t *testing.T) {
	equal(t, terms("हिन्दी में पानी"), []string{"हिन्दी", "में", "पानी"})
	equal(t, terms("தமிழ் மொழி"), []string{"தமிழ்", "மொழி"})
	equal(t, terms("한국 사람 이"), []string{"한국", "사람"})
	if got := terms("ภาษาไทย"); len(got) != len([]rune("ภาษาไทย"))-1 {
		t.Errorf("Thai has no spaces to cut at: %q", got)
	}
}

// "um" is a word in German and Portuguese, and Indonesian says a word twice for its plural.
func TestDigestKeepsWordsThatOnlyLookLikeFillers(t *testing.T) {
	for _, text := range []string{"Es geht um die Wurst, und um acht kommt er.", "Ele tem um carro e um filho.", "Anak anak itu makan sayur sayur."} {
		equal(t, Digest([]Cue{{0, 5, text}}, nil, 0)[0].Text, text)
	}
	equal(t, Digest([]Cue{{0, 5, "So this is, um, the the answer to it."}}, nil, 0)[0].Text, "So this is, the answer to it.")
}

func TestTracksUnderOtherCodes(t *testing.T) {
	track := func(language, kind string) rustle.Caption {
		return rustle.Caption{Language: language, Kind: kind, URL: "https://example.com/" + language}
	}
	pick := func(language, original string, tracks ...rustle.Caption) string {
		chosen, _ := SelectTrack(tracks, language, original)
		return chosen.Language
	}
	equal(t, pick("he", "", track("en", "manual"), track("iw", "manual")), "iw")
	equal(t, pick("tl", "", track("en", "manual"), track("fil", "manual")), "fil")
	equal(t, pick("nb", "", track("en", "manual"), track("no", "manual")), "no")
	equal(t, pick("", "id", track("en", "manual"), track("in", "asr")), "in")
	chinese := []rustle.Caption{track("zh-Hans", "manual"), track("zh-Hant", "manual")}
	equal(t, pick("zh-TW", "", chinese...), "zh-Hant")
	equal(t, pick("zh-CN", "", chinese[1], chinese[0]), "zh-Hans")
	// English when nothing says what is spoken, but not silently.
	chosen, notes := SelectTrack([]rustle.Caption{track("ja", "manual"), track("en", "manual")}, "", "")
	equal(t, chosen.Language, "en")
	if len(notes) != 1 || !strings.Contains(notes[0], "ja, en") {
		t.Errorf("notes: %q", notes)
	}
}
