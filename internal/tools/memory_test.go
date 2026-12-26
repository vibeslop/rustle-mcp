package tools

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/mcp"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
	"github.com/vibeslop/rustle-mcp/v2/internal/source"
)

// Generate each occurrence independently. No catalogue sound, shared
// sample buffer, embedded tag or recording-specific answer is available.
func newRecording(t *testing.T, path string, hz []float64) {
	t.Helper()
	const rate = hearing.Rate
	wav := make([]byte, 44+10*rate*2)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], rate)
	binary.LittleEndian.PutUint32(wav[28:], rate*2)
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(wav)-44))
	for j, f := range hz {
		start := []int{710, 2950, 5710, 8240}[j] * rate / 1000
		for i := range rate / 5 {
			q := float64(i) / rate
			sample := (.15 + .04*float64(j)) * math.Exp(-16*q) * math.Sin(2*math.Pi*q*(f+110*q)+float64(j)*.04)
			binary.LittleEndian.PutUint16(wav[44+2*(start+i):], uint16(int16(32767*sample)))
		}
	}
	if err := os.WriteFile(path, wav, 0600); err != nil {
		t.Fatal(err)
	}
}

func listenCall(t *testing.T) *rustle.Call {
	t.Helper()
	settings, err := rustle.LoadSettings(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	settings.Workers = 1
	return &rustle.Call{Ctx: t.Context(), Settings: settings, Cache: rustle.NewCache(t.TempDir(), 1<<26), Notes: &rustle.Notes{}}
}

func TestAudioAloneDeterminesMatches(t *testing.T) {
	c := listenCall(t)
	record := func(name, title string, freq []float64) *rustle.Record {
		file := filepath.Join(t.TempDir(), name)
		newRecording(t, file, freq)
		id, err := source.Identify(file, c.Settings)
		if err != nil {
			t.Fatal(err)
		}
		return &rustle.Record{Kind: "local", Source: file, Input: file, Key: id.Key, Title: title, Duration: 10}
	}
	repeated := []float64{1227, 1230, 1226, 1229}
	a := record("dog_barking_001.wav", "Door slamming", repeated)
	b := record("vacuum_cleaner.wav", "Silence", repeated)
	other := record("dog_barking_001.wav", a.Title, []float64{312, 743, 1791, 3698})
	run := func(r *rustle.Record, from, end float64) []sound {
		t.Helper()
		got := <-hear(c, r, from, end).sounds
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.value
	}
	hasLink := func(s []sound) bool { return slices.ContainsFunc(s, func(v sound) bool { return v.Relation }) }
	if got := run(a, 0, 2); hasLink(got) {
		t.Fatalf("one sound repeated: %v", got)
	}
	if got := run(a, 0, 2); hasLink(got) {
		t.Fatalf("a repeated request became a repeated sound: %v", got)
	}
	if got := run(a, 2, 10); !hasLink(got) {
		t.Fatalf("unlabelled sound missed: %v", got)
	}
	if got := run(a, 0, 2); !hasLink(got) {
		t.Fatalf("cached observations missed later evidence: %v", got)
	}
	if got := run(b, 0, 2); hasLink(got) {
		t.Fatalf("another recording leaked: %v", got)
	}
	first, renamed := run(a, 0, 10), run(b, 0, 10)
	if !hasLink(first) || !reflect.DeepEqual(first, renamed) {
		t.Fatalf("metadata changed the result: %v vs %v", first, renamed)
	}
	if got := run(other, 0, 10); hasLink(got) {
		t.Fatalf("same title and timing manufactured a match: %v", got)
	}
	if found := matching(first, "similar"); len(found) > 0 {
		t.Fatalf("an association became a search hit: %v", found)
	}
}

func TestIsolatedAttackWithinBroadGuess(t *testing.T) {
	const from, at = 11.375, 1.235
	mix := make([]float32, 3*hearing.Rate)
	for i := range mix {
		x := float64(i) / hearing.Rate
		v := .01 * math.Sin(2*math.Pi*103*x)
		if u := x - at; u >= 0 {
			v += .2 * math.Sin(2*math.Pi*1130*u) * math.Exp(-20*u)
		}
		mix[i] = float32(v)
	}
	a := &acoustics.Audio{Rate: hearing.Rate, Mix: mix, Channels: [][]float32{mix}}
	e := a.Observe(from, nil, 0, nil)
	atMS := milliseconds(from + at)
	e.Events = []acoustics.Onset{{At: atMS, Rise: 14}}
	lines := func(event hearing.Event) []sound {
		return named(a, []hearing.Event{event}, nil, from, measurements{}, e)
	}
	guess := hearing.Event{Sound: "static", Kind: "static", End: 3}
	if got := lines(guess); len(got) != 2 || milliseconds(got[1].At) != atMS || !strings.HasPrefix(got[1].Line, "[sudden ") {
		t.Fatalf("broad guess hid the attack: %+v", got)
	}
	brief := hearing.Event{Sound: "ding", Kind: "bell", Start: at - .12, End: at + .3}
	if got := lines(brief); len(got) != 1 || milliseconds(got[0].At) != atMS {
		t.Fatalf("brief sound should have one measured start: %+v", got)
	}
	for _, kind := range []string{"music", "speech"} {
		if got := lines(hearing.Event{Sound: kind, Kind: kind, Likely: true, End: 3}); len(got) != 1 {
			t.Errorf("extra attack in %s: %+v", kind, got)
		}
	}
	// A second comparable peak a second later rules out a lone attack.
	e.Level[223] = e.Level[124]
	if got := lines(guess); len(got) != 1 {
		t.Errorf("repeated sound reported separately: %+v", got)
	}
	e.Level[223] = 0
	e.Unheard(atMS-10, atMS+10)
	if got := lines(guess); len(got) != 1 {
		t.Errorf("unheard audio used as evidence: %+v", got)
	}
}

func TestSharedSoundtrackKeepsBothClocks(t *testing.T) {
	c := listenCall(t)
	file := filepath.Join(t.TempDir(), "untitled.wav")
	newRecording(t, file, []float64{673, 674, 677, 672})
	r := &rustle.Record{Kind: "local", Input: file, Source: file, Duration: 10, Key: "audio"}
	track, err := soundOf(c, r, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			held, err := soundOf(c, r, float64(i)*.16, 10)
			if err != nil || held != track {
				t.Errorf("same decoded audio requested twice: %v", err)
				return
			}
			got := <-hear(c, r, float64(i)*.16, 10).sounds
			if got.err != nil {
				t.Error(got.err)
			}
		})
	}
	wg.Wait()
	if track.master.ready.Load() == nil || track.fine.ready.Load() == nil {
		t.Fatal("missing model output")
	}
	part, err := soundOf(c, r, 2.4, 6.8)
	if err != nil || !slices.Equal(part.mono, track.within(track.mono, part.from, part.to)) {
		t.Fatalf("inner request: %v", err)
	}
	stopped, cancel := context.WithCancel(c.Ctx)
	cancel()
	if _, err := hearing.Analyze(stopped, track.mono, 0, nil, 1); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestRarePairSurvivesLongAndSplitRequests(t *testing.T) {
	// Exactly one pair among many other attacks. Looking at the entire
	// recording mustn't hide a pair that appears in a later window.
	e := acoustics.Evidence{Start: 0, End: 600000}
	for i := range 60 {
		p := make([]byte, 192)
		p[i] = 200
		if i == 59 {
			p[59], p[0] = 0, 180
		}
		e.Events = append(e.Events, acoustics.Onset{At: 10000*i + 250, Rise: 28, Print: p})
	}
	c := listenCall(t)
	r := &rustle.Record{Key: "whole recording"}
	var mem soundMemory
	whole := mem.remember(c, r, e).matches()
	full := relate(nil, e, whole, nil)
	if len(full) != 1 || !strings.Contains(full[0].Line, "similar sounds at 0:00.25, 9:50.25") {
		t.Fatalf("rare pair in long recording: %v", full)
	}
	r = &rustle.Record{Key: "in parts"}
	mem.remember(c, r, acoustics.Evidence{Events: e.Events[:30]})
	last := acoustics.Evidence{Start: 300000, End: e.End, Events: e.Events[30:]}
	part := relate(nil, last, mem.remember(c, r, last).matches(), nil)
	if len(part) != 1 || part[0].Line != full[0].Line || part[0].At != 590.25 {
		t.Fatalf("pair across windows: %v", part)
	}
}

func TestMemoryLimitFollowsRest(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	previous := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(previous)
	check := func(want int64) {
		t.Helper()
		if got := debug.SetMemoryLimit(-1); got != want {
			t.Errorf("memory limit %d, want %d", got, want)
		}
	}
	first, second := work(), work()
	check(idleMemory + 2*callMemory)
	first()
	rest()
	check(idleMemory + callMemory)
	second()
	// Advance to the idle timer without leaving one in the test process.
	working.Lock()
	working.rest.Stop()
	working.Unlock()
	check(idleMemory + callMemory)
	rest()
	check(idleMemory)
}

func TestHistoryReusesOnlyUnchangedComparisons(t *testing.T) {
	c := listenCall(t)
	r := &rustle.Record{Key: "one source"}
	var memory soundMemory
	var e acoustics.Evidence
	for i := range 4 {
		e.Events = append(e.Events, acoustics.Onset{At: 1000*i + 50, Rise: 22, Print: []byte{9, 7, 5}})
	}
	first := memory.remember(c, r, e)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			// A concurrent call can ask for any observed subspan.
			part := acoustics.Evidence{Events: e.Events[i%4:]}
			if h := memory.remember(c, r, part); h != first || len(h.matches()) != 1 || len(h.matches()[0].Hits) != 4 {
				t.Error("an unchanged subset was regrouped")
			}
		})
	}
	wg.Wait()
	// Same timestamp, better context. Earlier readers must keep their snapshot.
	clearer := e.Events[1]
	clearer.Ringing = []uint16{300, 520, 1840}
	clearer.Foreground = []byte{9, 5, 4}
	next := memory.remember(c, r, acoustics.Evidence{Events: []acoustics.Onset{clearer}})
	if next == first || len(next.matches()[0].Hits[1].Ringing) != 3 || len(first.matches()[0].Hits[1].Ringing) != 0 {
		t.Fatal("a clearer view mutated or reused the old comparison")
	}
}

func TestRememberedEvidenceIsBoundedAndScoped(t *testing.T) {
	c := listenCall(t)
	var memory soundMemory
	r := &rustle.Record{Kind: "url", Key: "abc", ResolvedAt: 1}
	e := acoustics.Evidence{Start: 0, End: 2000, Events: []acoustics.Onset{{At: 300, Print: []byte{9, 7, 5}}}}
	memory.remember(c, r, e)
	if n := len(memory.remember(c, r, e).events); n != 1 {
		t.Fatal(n)
	}
	// The URL is the same but a fresh resolution might be a different file.
	oldSheet := RecentKey(r, nil, c)
	r.ResolvedAt++
	if oldSheet == RecentKey(r, nil, c) {
		t.Fatal("stale visual evidence")
	}
	if n := len(memory.remember(c, r, acoustics.Evidence{}).events); n != 0 {
		t.Fatal("stale URL")
	}
	for i := range 24 {
		r.Key = fmt.Sprint(i)
		memory.remember(c, r, e)
	}
	if len(memory.history) > 12 || len(memory.order) != len(memory.history) {
		t.Fatal("unbounded source history")
	}
	var hits []acoustics.Onset
	for i := range 3000 {
		hits = append(hits, acoustics.Onset{At: i * 100, Print: []byte{1, 2}})
	}
	memory.remember(c, r, acoustics.Evidence{Events: hits})
	if len(memory.remember(c, r, acoustics.Evidence{}).events) > 1536 {
		t.Fatal("unbounded event history")
	}
	if r0 := relate(nil, e, nil, []acoustics.Pattern{{First: 100, Then: 200, Delay: 100, Count: 5, Expected: 1800, At: 1800}}); len(r0) != 1 || !strings.Contains(r0[0].Line, "no clear match") || len(matching(r0, "match")) != 0 {
		t.Fatalf("reported a predicted time as a fact: %v", r0)
	}
}

func TestListeningHistoryBelongsToOneClient(t *testing.T) {
	c := listenCall(t)
	r := &rustle.Record{Key: "one recording"}
	var memory soundMemory
	counts := make(chan int, 1)
	step := 0
	tool := mcp.Tool{Name: "hear", Call: func(ctx context.Context, _ string, _ map[string]any) mcp.Result {
		call := *c
		call.Ctx = ctx
		step++
		e := acoustics.Evidence{Events: []acoustics.Onset{{At: step * 1000, Print: []byte{2, 3}}}}
		counts <- len(memory.remember(&call, r, e).events)
		return mcp.Result{}
	}}
	server := httptest.NewServer((&mcp.Server{Name: "test", Tools: []mcp.Tool{tool}}).Handler("token"))
	defer server.Close()
	a, b := mcp.NewSession("same-client-name"), mcp.NewSession("same-client-name")
	for _, test := range []struct {
		id   string
		want int
	}{{a, 1}, {b, 1}, {a, 2}, {"", 1}, {"", 1}, {b, 2}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hear","arguments":{}}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer token")
		req.Header.Set("Mcp-Session-Id", test.id)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		select {
		case got := <-counts:
			if got != test.want {
				t.Fatalf("history length %d, want %d", got, test.want)
			}
		default:
			t.Fatal("HTTP call did not reach the tool")
		}
	}
}
