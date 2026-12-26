package tools

import (
	"context"
	"fmt"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// voicesMet is held while a video's voices are read, compared and written back: parts of
// one video are often heard side by side.
var voicesMet sync.Mutex

// Tests stand in for it.
var tellVoices = func(ctx context.Context, pcm []float32, steps [][]float32) (hearing.Speakers, error) {
	return hearing.Hear(ctx, pcm, steps, 0)
}

// takingTurns is a line wherever another voice begins to talk, "[voice B]". One voice alone
// needs no telling.
func takingTurns(c *rustle.Call, record *rustle.Record, pcm []float32, steps [][]float32, offset float64) ([]sound, error) {
	heard, err := tellVoices(c.Ctx, pcm, steps)
	if err != nil {
		return nil, err
	}
	voicesMet.Lock()
	defer voicesMet.Unlock()
	var known []hearing.Voice
	voicesKept := fmt.Sprintf("voices-2-%d.json", mediaRevision(record))
	c.Cache.ReadJSON(record.Key, voicesKept, &known)
	turns, all := heard.Sort(known)
	_ = c.Cache.WriteJSON(record.Key, voicesKept, all)
	if len(all) < 2 {
		return nil, nil
	}
	var out []sound
	for _, t := range turns {
		out = append(out, sound{At: offset + t.At, Line: "[voice " + voiceName(t.Voice) + "]", Turn: true})
	}
	return out, nil
}

// voiceName is A to Z, then AA, AB and on.
func voiceName(i int) string {
	if i < 26 {
		return string(rune('A' + i))
	}
	return voiceName(i/26-1) + voiceName(i%26)
}
