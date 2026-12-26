package tools

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// hears stands in for the letter model: it hears words, and counts how often and how many
// seconds it was asked to listen to.
func hears(t *testing.T, words ...hearing.Word) (seconds *[]float64) {
	before := speechWrite
	t.Cleanup(func() { speechWrite = before })
	seconds = &[]float64{}
	speechWrite = func(_ context.Context, track *soundtrack) ([]hearing.Word, error) {
		*seconds = append(*seconds, rustle.MS(float64(len(track.mono))/hearing.Rate))
		return words, nil
	}
	return seconds
}

func TestSpeechByEar(t *testing.T) {
	ffmpegPath := needFFmpeg(t)
	noWhisper(t)
	audio := filepath.Join(tempDir(t), "talk.flac")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono", "-t", "700",
		"-c:a", "flac", "-y", audio).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	s := testSettings(t)
	record := func(key string) *rustle.Record {
		return &rustle.Record{Key: strings.Repeat(key, 32), Kind: "url", Source: "https://example.com/talk.flac", Title: "Talk",
			ResolvedAt: time.Now().UnixMilli(), Input: audio, Captions: []rustle.Caption{}}
	}

	t.Run("a span is heard with its edges, and each word is told once", func(t *testing.T) {
		// Times are within the sound handed over, which starts a second early, at 9 s.
		seconds := hears(t, hearing.Word{Start: 0.4, End: 0.9, Text: "bifor"}, hearing.Word{Start: 1.1, End: 1.5, Text: "nou"},
			hearing.Word{Start: 1.6, End: 2, Text: "nou"}, hearing.Word{Start: 20.9, End: 21.4, Text: "last"},
			hearing.Word{Start: 21, End: 21.5, Text: "after"})
		first := record("a")
		got := readOK(t, first, offline, from(10), until(30), transcribing(), withSettings(s))
		equal(t, got.text, "0:10 nou nou\n0:29 last")
		equal(t, rustle.Compact(got.meta), `{"title":"Talk","duration":700,"captions":"by ear","span":[10,30]}`)
		equal(t, got.notes, []string{readingByEar})
		equal(t, readOK(t, first.Copy(), offline, from(10), until(30), transcribing(), withSettings(s)).text, got.text)
		// Heard once: the second answer came from the cache.
		equal(t, *seconds, []float64{22})
		// After a fresh resolution the same URL can point at new audio.
		updated := first.Copy()
		updated.ResolvedAt++
		equal(t, readOK(t, updated, offline, from(10), until(30), transcribing(), withSettings(s)).text, got.text)
		equal(t, *seconds, []float64{22, 22})
	})

	t.Run("a call hears so much and says where to go on", func(t *testing.T) {
		hears(t, hearing.Word{Start: 1, End: 2, Text: "wan"})
		got := readOK(t, record("b"), offline, transcribing(), withSettings(s))
		equal(t, metaField(got.meta, "next_start_seconds"), any(600.0))
		equal(t, got.notes, []string{readingByEar, "transcribed up to 10:00. Call again with start_seconds=600 for more"})
	})

	t.Run("a digest of letters is all of them", func(t *testing.T) {
		hears(t, hearing.Word{Start: 1, End: 2, Text: "ola"}, hearing.Word{Start: 200, End: 201, Text: "adios"})
		got := readOK(t, record("e"), offline, until(300), transcribing(), detail("digest"), withSettings(s))
		if !strings.Contains(got.text, "ola") || !strings.Contains(got.text, "adios") || metaField(got.meta, "digest") != nil {
			t.Errorf("%s\n%s", got.text, rustle.Compact(got.meta))
		}
	})

	t.Run("a video without sound", func(t *testing.T) {
		seconds := hears(t)
		silent := record("c")
		silent.Duration, silent.HasAudio, silent.HasVideo = 10, rustle.Bool(false), rustle.Bool(true)
		silent.Width, silent.Height, silent.FPS = 64, 64, 10
		equal(t, readFails(t, silent, offline, transcribing(), withSettings(s)).Code, "NO_AUDIO_TRACK")
		equal(t, len(*seconds), 0)
	})
}

func TestWhenSpeechIsHeard(t *testing.T) {
	missing := rustle.Fail("No captions.", "NO_CAPTIONS", "")
	s := testSettings(t)
	ask := func(err error, seconds float64) (bool, []string) {
		c := newCall(t, s, "test")
		return byEar(c, err, seconds, false), c.Notes.List()
	}
	noWhisper(t)
	for _, e := range []error{missing, rustle.Fail("", "CAPTIONS_UNAVAILABLE", ""), rustle.Fail("", "RATE_LIMITED", "")} {
		if yes, _ := ask(e, 600); !yes {
			t.Errorf("not for %v", e)
		}
	}
	if yes, _ := ask(nil, 10); yes {
		t.Error("for captions that were read")
	}
	if yes, _ := ask(rustle.Fail("", "BAD_INTERVAL", ""), 10); yes {
		t.Error("for a mistake in the arguments")
	}
	yes, notes := ask(missing, 601)
	equal(t, []any{yes, notes}, []any{false, []string{"Rustle can hear the speech itself, in spans of up to 600 s"}})
	if !byEar(newCall(t, s, "test"), missing, 3600, true) {
		t.Error("a search may hear an hour")
	}
	t.Setenv("RUSTLE_SPEECH", "0")
	if yes, _ := ask(missing, 10); yes {
		t.Error("where the user turned it off")
	}
	// The user's own whisper.cpp starts by itself on short spans.
	bin, _, model := fakeWhisper(t)
	t.Setenv("PATH", bin)
	t.Setenv("RUSTLE_WHISPER_MODEL", model)
	if yes, _ := ask(missing, 120); !yes {
		t.Error("not with whisper.cpp")
	}
	if yes, _ := ask(missing, 121); yes {
		t.Error("a long span with whisper.cpp, unasked")
	}
}
