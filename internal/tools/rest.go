package tools

import (
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
)

const (
	// callMemory is what a call may use before garbage is collected eagerly: a little over
	// what the largest watch holds at once. Below that, collecting takes longer than decoding.
	callMemory = 230 << 20
	idleMemory = 40 << 20
	restAfter  = 1500 * time.Millisecond
)

var working struct {
	sync.Mutex
	calls int
	rest  *time.Timer
}

// work counts a call in; the function it returns counts it out.
func work() func() {
	w := &working
	w.Lock()
	defer w.Unlock()
	w.calls++
	limitMemory(w.calls)
	if w.rest != nil {
		w.rest.Stop()
	}
	return func() {
		w.Lock()
		defer w.Unlock()
		w.calls--
		if w.calls == 0 {
			// Until rest drops the networks, the live heap alone can exceed
			// the idle limit. Collecting on every replay cannot shrink it.
			w.rest = time.AfterFunc(restAfter, rest)
		} else {
			limitMemory(w.calls)
		}
	}
}

func rest() {
	working.Lock()
	if working.calls != 0 {
		working.Unlock()
		return
	}
	limitMemory(0)
	working.Unlock()
	tracks.keep(nil, 10<<20)
	hearing.Rest()
	debug.FreeOSMemory()
}

// limitMemory leaves a limit the user set alone.
func limitMemory(calls int) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(int64(idleMemory + calls*callMemory))
	}
}
