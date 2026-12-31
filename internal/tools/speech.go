package tools

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
	"github.com/vibeslop/rustle-mcp/v2/internal/transcript"
)

const (
	// whisperUnasked is the longest span transcribed with the user's whisper.cpp when nobody
	// asked for it: how fast it is depends on their model.
	whisperUnasked = MaxFrames
	// byEarCaptions is what results call speech Rustle heard itself.
	byEarCaptions = "by ear"
	// A change to the letter model or its audio input invalidates old readings.
	lettersVersion = 8
)

// readingByEar tells the agent what the letters are. Without it, agents took them for a
// foreign language or for noise.
const readingByEar = "speech was heard by ear: written as it sounds in a-z, whatever the language, with wrong and missing letters. " +
	"Read it aloud, use the picture, title and context, and give the words in the language's own script. " +
	"Where it could be several things, say so instead of guessing"

// Tests stand in for it.
var speechWrite = func(ctx context.Context, track *soundtrack) ([]hearing.Word, error) {
	track = track.forSpeech()
	steps, err := track.heard(ctx)
	if err != nil {
		return nil, err
	}
	return hearing.Write(ctx, track.mono, steps, 0)
}

// listensToSpeech reports whether Rustle may write speech down itself.
func listensToSpeech() bool { return os.Getenv("RUSTLE_SPEECH") != "0" }

// A search returns only its matches, so one call may hear far more than it could show: an hour,
// a piece at a time, for as long as an agent's client is sure to wait.
const (
	searchSeconds = 3600
	searchFor     = 40 * time.Second
)

// byEar reports whether speech whose captions failed with err is to be heard from the sound
// instead: `seconds` of it, or as much as a call takes when that is 0. When the span is too
// long for that, a note says what to ask for.
func byEar(c *rustle.Call, err error, seconds float64, searching bool) bool {
	if !rustle.HasCode(err, "NO_CAPTIONS", "CAPTIONS_UNAVAILABLE", "RATE_LIMITED", "YOUTUBE_ACCESS_DENIED") {
		return false
	}
	longest := float64(WhisperSeconds)
	if SpeechAvailable() {
		longest = whisperUnasked
	} else if !listensToSpeech() {
		return false
	} else if searching {
		longest = searchSeconds
	}
	if seconds > longest {
		c.Notes.Add(fmt.Sprintf("Rustle can hear the speech itself, in spans of up to %s s", rustle.Short(longest)))
		return false
	}
	return true
}

// Speech heard by ear is broken where the speaker pauses: at a pause that ends a sentence, or
// at a shorter one when the phrase is getting long. Cut anywhere else, as captions are at each
// frame, it lost the agent the words and what was around them.
const (
	phrasePause, phraseBreath = 0.6, 0.25
	phraseLong, phraseLongest = 4.0, 8.0
)

// phrases joins words heard by ear into what was said in one go.
func phrases(words []transcript.Cue) (out []transcript.Cue) {
	for _, w := range words {
		if k := len(out) - 1; k >= 0 {
			p := &out[k]
			pause, long := w.Start-p.End, w.End-p.Start
			if pause < phrasePause && long < phraseLongest && !(pause >= phraseBreath && p.End-p.Start >= phraseLong) {
				p.End, p.Text = w.End, p.Text+" "+w.Text
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

// recognize writes down what is said in [start, stop) of a probed record as it sounds.
func recognize(c *rustle.Call, record *rustle.Record, start, stop float64) (*transcribed, error) {
	if !listensToSpeech() {
		return nil, rustle.Fail("Hearing speech is turned off here.", "SPEECH_UNAVAILABLE", speechInstall)
	}
	if record.HasAudio != nil && !*record.HasAudio {
		return nil, rustle.NoAudioTrack(record.Title)
	}
	out := &transcribed{duration: record.Duration, captions: byEarCaptions}
	began := time.Now()
	for out.stop = start; out.stop < stop; {
		piece := time.Now()
		to := min(stop, out.stop+WhisperSeconds)
		cues, err := writeDown(c, record, out.stop, to)
		if err != nil {
			return nil, err
		}
		out.cues, out.stop = append(out.cues, cues...), to
		// The next piece would take about as long as this one.
		if time.Since(began)+time.Since(piece) > searchFor {
			break
		}
	}
	if len(out.cues) == 0 {
		c.Notes.Add("no speech was heard")
	} else {
		c.Notes.Add(readingByEar)
	}
	return out, nil
}

// writeDown is the words heard in [start, stop), which one call can hold in memory; cached.
func writeDown(c *rustle.Call, record *rustle.Record, start, stop float64) ([]transcript.Cue, error) {
	name := fmt.Sprintf("letters-%d-%d-%d-%d.json", lettersVersion, mediaRevision(record), milliseconds(start), milliseconds(stop))
	var known heard
	if !c.Cache.ReadJSON(record.Key, name, &known) {
		track, err := soundOf(c, record, start, stop)
		if err != nil {
			return nil, err
		}
		words, err := speechWrite(c.Ctx, track)
		if err != nil {
			return nil, err
		}
		from := track.from
		known.Cues = []heardCue{}
		for _, w := range words {
			if at := rustle.MS(from + w.Start); at >= start && at < stop {
				known.Cues = append(known.Cues, heardCue{at, rustle.MS(from + w.End), w.Text})
			}
		}
		_ = c.Cache.WriteJSON(record.Key, name, known)
	}
	var cues []transcript.Cue
	for _, w := range known.Cues {
		cues = append(cues, transcript.Cue{Start: w.Start, End: w.End, Text: w.Text})
	}
	return cues, nil
}
