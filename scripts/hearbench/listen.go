// Command hearbench writes what Rustle hears in a work folder's scenes, for score.py:
//
//	go run ./scripts/hearbench /tmp/hear > /tmp/hear/listen.json
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
)

func main() {
	if len(os.Args) != 2 {
		fail(fmt.Errorf("usage: hearbench <work>"))
	}
	files, err := filepath.Glob(filepath.Join(os.Args[1], "scenes", "*.wav"))
	if err != nil {
		fail(err)
	}
	type event struct {
		Label      string  `json:"label"`
		Start      float64 `json:"start"`
		End        float64 `json:"end"`
		Confidence float64 `json:"confidence"`
		Likely     bool    `json:"likely"`
	}
	heard := map[string][]event{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			fail(err)
		}
		// mix.py writes 16-bit mono at 16 kHz behind the plainest header, 44 bytes.
		data = data[44:]
		pcm := make([]float32, len(data)/2)
		for i := range pcm {
			pcm[i] = float32(int16(binary.LittleEndian.Uint16(data[2*i:]))) / 32768
		}
		report, err := hearing.Listen(context.Background(), pcm, hearing.Options{})
		if err != nil {
			fail(err)
		}
		events := []event{}
		for _, e := range report.Events {
			for _, label := range append([]string{e.Sound}, e.Details...) {
				events = append(events, event{label, e.Start, e.End, e.Confidence, e.Likely})
			}
		}
		heard[strings.TrimSuffix(filepath.Base(file), ".wav")] = events
	}
	if err := json.NewEncoder(os.Stdout).Encode(heard); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "hearbench:", err)
	os.Exit(1)
}
