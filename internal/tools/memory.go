package tools

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/mcp"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

func milliseconds(t float64) int { return int(math.Round(t * 1000)) }
func stamp(ms int) string        { return rustle.LabelTime(float64(ms)/1000, 2) }

// A URL or an embedded video can change while retaining its cache key.
// A local file's key already includes its revision.
func mediaRevision(r *rustle.Record) int64 {
	if r.Kind == "url" || r.PageURL != "" {
		return r.ResolvedAt
	}
	return 0
}

type recording struct {
	cache        *rustle.Cache
	key, session string
	revision     int64
}

// Comparisons depend only on this immutable set of events. New evidence
// creates a new history. Concurrent readers can still finish using the old
// one, and comparisons never run under the shared memory lock.
type soundHistory struct {
	events []acoustics.Onset
	once   sync.Once
	groups []acoustics.Match
}

func (h *soundHistory) matches() []acoustics.Match {
	h.once.Do(func() { h.groups = acoustics.Matches(h.events) })
	return h.groups
}

type soundMemory struct {
	sync.Mutex
	history map[recording]*soundHistory
	order   []recording
}

var rememberedSounds soundMemory

// Cross-call evidence is local to this recording and session. The disk
// cache contains only measurements for the exact span it was made from.
// A second client watching the same video starts with an empty history.
func (m *soundMemory) remember(c *rustle.Call, r *rustle.Record, e acoustics.Evidence) *soundHistory {
	session, remote := mcp.Session(c.Ctx)
	if remote && session == "" || r.Key == "" || c.Ctx.Err() != nil {
		return &soundHistory{events: e.Merge(nil)}
	}
	key := recording{c.Cache, r.Key, session, mediaRevision(r)}
	m.Lock()
	defer m.Unlock()
	if m.history == nil {
		m.history = make(map[recording]*soundHistory)
	}
	if i := slices.Index(m.order, key); i >= 0 {
		m.order = slices.Delete(m.order, i, i+1)
	}
	m.order = append(m.order, key)
	if len(m.order) > 12 {
		delete(m.history, m.order[0])
		m.order = slices.Delete(m.order, 0, 1)
	}
	var old []acoustics.Onset
	if prior := m.history[key]; prior != nil {
		if e.AlreadyIn(prior.events) {
			return prior
		}
		old = prior.events
	}
	events := e.Merge(old)
	current := &soundHistory{events: events}
	// Bound the number of prints, never keeping recordings in this history.
	// Avoid retaining the larger backing slice when the earliest sounds age out.
	if len(events) > 1536 {
		m.history[key] = &soundHistory{events: slices.Clone(events[len(events)-1536:])}
	} else {
		m.history[key] = current
	}
	return current
}

// compare is deliberately outside the per-span cache. Watching a later
// span can clarify an earlier one, even when its text was already cached.
func (ears *ears) compare(c *rustle.Call, r *rustle.Record, known *heardSpan, track *soundtrack) []sound {
	e := known.Evidence
	if e.End <= e.Start {
		return known.Sounds
	}
	ears.groups = rememberedSounds.remember(c, r, e).matches()
	if len(ears.groups) == 0 {
		return known.Sounds
	}
	check := func(q acoustics.Probe) bool {
		probe := func(t *soundtrack, db []float32, n int) bool {
			a := acoustics.Audio{Channels: [][]float32{t.mono}, Rate: hearing.Rate}
			return q.SimilarNear(db, n, milliseconds(t.from), &a)
		}
		if track != nil {
			db, n := track.master.ready.Load().Spectrum()
			return probe(track, db, n)
		}
		// A cached result may acquire a new question from a later span.
		// Revisit only the few hundred ms that could change the answer.
		when := float64(q.At) / 1000
		from, to := max(0, when-0.32), min(float64(e.End)/1000, when+0.38)
		if held := tracks.overlap(audioKey(c, r), from, to); held != nil && held.from <= from && held.from+float64(len(held.mono))/hearing.Rate >= to {
			if a := held.master.ready.Load(); a != nil {
				db, n := a.Spectrum()
				return probe(held, db, n)
			}
		}
		part, err := soundOf(c, r, from, to)
		if err != nil {
			return true
		}
		db, n := hearing.Spectrum(part.mono)
		return probe(part, db, n)
	}
	return relate(known.Sounds, e, ears.groups, e.Patterns(ears.groups, check))
}

// A repeatable spectral peak gives an unnamed sound a useful description.
// Its frequency is a band centre, not necessarily the pitch.
func peakOf(g acoustics.Match) string {
	if len(g.Hits) < 3 {
		return ""
	}
	low, high := g.Hits[0].Hz, g.Hits[0].Hz
	for _, o := range g.Hits[1:] {
		low, high = min(low, o.Hz), max(high, o.Hz)
	}
	if low < 100 || high > low+low/8 {
		return ""
	}
	return fmt.Sprintf("peak ~%d Hz", ((low+high+10)/20)*10)
}

// Temporal observations have no class names. A recurring unknown sound is
// useful evidence, but similarity cannot identify a particular object.
func relate(base []sound, e acoustics.Evidence, groups []acoustics.Match, patterns []acoustics.Pattern) []sound {
	out := slices.Clone(base)
	add := func(at int, line string) {
		out = append(out, sound{At: float64(at) / 1000, Line: "[" + line + "]", Relation: true})
	}
	used := map[int]bool{}
	example := func(t int) string {
		for _, g := range groups {
			if slices.ContainsFunc(g.Hits, func(h acoustics.Onset) bool { return h.At == t }) {
				used[g.Hits[0].At] = true
				if peak := peakOf(g); peak != "" {
					return stamp(t) + " (" + peak + ")"
				}
				break
			}
		}
		return stamp(t)
	}
	for _, p := range patterns {
		var line string
		if p.First == p.Then {
			line = fmt.Sprintf("sound like %s every ~%s s", example(p.First), rustle.Short(float64(p.Delay)/1000))
		} else {
			line = fmt.Sprintf("%d similar pairs like %s → %s, ~%s s apart", p.Count, example(p.First), example(p.Then), rustle.Short(float64(p.Delay)/1000))
			if p.Expected > p.Delay {
				line += ". After " + stamp(p.Expected-p.Delay)
			}
		}
		if p.Other > 0 {
			line += ", different sound at " + stamp(p.Other)
		} else if p.Expected > 0 {
			line += ", no clear match near " + stamp(p.Expected)
		}
		add(p.At, line)
	}
	for _, g := range acoustics.Standalone(groups) {
		if len(out)-len(base) >= 3 {
			break
		}
		if used[g.Hits[0].At] {
			continue
		}
		local := -1
		for i, h := range g.Hits {
			if h.At >= e.Start && h.At < e.End {
				local = i
				break
			}
		}
		if local < 0 {
			continue
		}
		first, last := g.Hits[0], g.Hits[len(g.Hits)-1]
		var line string
		if len(g.Hits) > 4 {
			line = fmt.Sprintf("%d similar sounds %s–%s", len(g.Hits), stamp(first.At), stamp(last.At))
			if g.Every > 0 {
				line += ", every " + rustle.Short(float64(g.Every)/1000) + " s"
			}
			if local > 0 && local < len(g.Hits)-1 {
				line += ", here at " + stamp(g.Hits[local].At)
			}
		} else {
			times := make([]string, len(g.Hits))
			for i, h := range g.Hits {
				times[i] = stamp(h.At)
			}
			line = "similar sounds at " + strings.Join(times, ", ")
		}
		if peak := peakOf(g); peak != "" {
			line += ", " + peak
		}
		if first.Pan > 45 && last.Pan > 45 {
			line += ", right"
		} else if first.Pan < -45 && last.Pan < -45 {
			line += ", left"
		}
		add(g.Hits[local].At, line)
	}
	return out
}
