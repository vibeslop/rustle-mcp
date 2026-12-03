package tools

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	pictures "image"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vibeslop/rustle-mcp/internal/rustle"
	"github.com/vibeslop/rustle-mcp/internal/testmedia"
)

// harnesses are the names clients give in initialize. Rustle answers every name the same
// way; this table checks that it does, offline, instead of a paid session in each harness.
// claude-code, codex-mcp-client (from Codex's source) and antigravity-client (captured from
// Antigravity's initialize) are verified; the others are what those clients were last
// known to send, and stand for any name, as the empty one does.
var harnesses = []struct{ harness, client string }{
	{"Claude Code", "claude-code"},
	{"Codex CLI and app", "codex-mcp-client"},
	{"Antigravity", "antigravity-client"},
	{"Grok Build, formerly Cursor", "cursor-vscode"},
	{"Grok Build CLI", "cursor-agent"},
	{"Gemini CLI", "gemini-cli-mcp-client"},
	{"VS Code", "Visual Studio Code"},
	{"an unnamed client", ""},
}

// block is a content block with its _meta, which toolResult leaves out.
type block struct {
	Type, Text, Data, MimeType string
	Meta                       map[string]any `json:"_meta"`
}

func blocks(t *testing.T, s *session, name string, args map[string]any) []block {
	t.Helper()
	r := s.request("tools/call", map[string]any{"name": name, "arguments": args})
	if r.Error != nil {
		t.Fatalf("%s: %s", name, r.Error.Message)
	}
	var result struct {
		Content []block `json:"content"`
		IsError bool    `json:"isError"`
	}
	if err := json.Unmarshal(r.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s %v: %s", name, args, result.Content[0].Text)
	}
	return result.Content
}

func TestEveryHarnessGetsTheSameResultsInsideEveryHarnessLimit(t *testing.T) {
	settings := testSettings(t)
	needFFmpeg(t, settings)
	inspection := testmedia.Inspection()
	settings.MediaRoots = append(settings.MediaRoots, rustle.Real(filepath.Dir(inspection)))
	dir := tempDir(t)
	settings.MediaRoots = append(settings.MediaRoots, dir)
	beep := filepath.Join(dir, "beep.wav")
	if err := testmedia.WriteBeep(beep); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rustle.FlushRecords)
	calls := []struct {
		tool string
		args map[string]any
	}{
		{"watch_video", map[string]any{"source": inspection, "frames": 12}},
		{"watch_video", map[string]any{"source": inspection, "start_seconds": 4.5, "fps": 4, "frames": 6, "crop": []float64{0.4, 0.3, 0.4, 0.5}}},
		{"inspect_frame", map[string]any{"source": inspection, "at_seconds": 5.2}},
		{"inspect_frame", map[string]any{"source": inspection, "at_seconds": 2, "detail": "full"}},
		{"watch_video", map[string]any{"source": beep, "listen": true}},
		{"watch_video", map[string]any{"source": beep, "listen": "audio"}},
	}
	var first [][]block
	var firstTools json.RawMessage
	for _, h := range harnesses {
		t.Run(h.harness, func(t *testing.T) {
			s := connectWith(t, settings, Default, h.client)
			listed := s.request("tools/list", map[string]any{}).Result
			if firstTools == nil {
				firstTools = listed
			} else if !bytes.Equal(listed, firstTools) {
				t.Errorf("tools differ from %s's", harnesses[0].harness)
			}
			var got [][]block
			for _, c := range calls {
				content := blocks(t, s, c.tool, c.args)
				got = append(got, content)
				for _, b := range content {
					switch b.Type {
					case "image":
						checkImage(t, b)
					case "audio":
						if b.MimeType != "audio/flac" {
							t.Errorf("audio as %s", b.MimeType)
						}
					}
				}
			}
			// listen=true is a picture of the sound, which every harness shows the model.
			if kinds := types(got[4]); !slices.Equal(kinds, []string{"text", "image"}) {
				t.Errorf("listen=true gave %v, want text and a spectrogram", kinds)
			}
			if kinds := types(got[5]); !slices.Equal(kinds, []string{"text", "audio"}) {
				t.Errorf("listen=audio gave %v", kinds)
			}
			if first == nil {
				first = got
				return
			}
			for i := range got {
				a, _ := json.Marshal(got[i])
				b, _ := json.Marshal(first[i])
				if !bytes.Equal(a, b) {
					t.Errorf("%s %v differs from %s's result", calls[i].tool, calls[i].args, harnesses[0].harness)
				}
			}
		})
	}
}

func types(content []block) []string {
	var kinds []string
	for _, b := range content {
		kinds = append(kinds, b.Type)
	}
	return kinds
}

// checkImage holds an image to the strictest limits of the harnesses: Claude Code
// re-encodes past 2000 px or 3.75 MB, and Codex shrinks to a 768 px short side unless
// the block asks for the original.
func checkImage(t *testing.T, b block) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(b.Data)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 3_750_000 {
		t.Errorf("an image of %d bytes", len(data))
	}
	config, _, err := pictures.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if max(config.Width, config.Height) > rustle.MaxEdge {
		t.Errorf("an image of %dx%d", config.Width, config.Height)
	}
	if b.Meta["codex/imageDetail"] != "original" {
		t.Errorf("image _meta %v", b.Meta)
	}
}
