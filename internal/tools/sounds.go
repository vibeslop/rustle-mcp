package tools

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/hearing"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// listenSeconds is the longest span whose sounds are named. An overview of an hour would
// download and decode an hour of audio to describe a few dozen frames.
const listenSeconds = partSeconds

// sound is one thing heard, ready to lay out under the frame it starts in.
type sound struct {
	At     float64 `json:"at"`
	Line   string  `json:"line"`
	Speech bool    `json:"speech,omitempty"`
	// Turn is a change of voice, which belongs before the words said with it.
	Turn bool `json:"turn,omitempty"`
	// A possible gap must never become a positive query hit.
	Relation bool `json:"-"`
}

// ears hear a span in two steps: moments, the instants something struck, come first, since
// the frames wait for them; naming the sounds takes several times as long and doesn't hold
// the frames up.
type ears struct {
	moments chan []float64
	sounds  <-chan outcome[[]sound]
	// Read after sounds delivers its result.
	groups []acoustics.Match
}

// heardSpan is what the cache keeps of a span.
type heardSpan struct {
	Moments  []float64          `json:"moments"`
	Sounds   []sound            `json:"sounds"`
	Evidence acoustics.Evidence `json:"evidence"`
}

func hear(c *rustle.Call, record *rustle.Record, start, end float64) *ears {
	e := &ears{moments: make(chan []float64, 1)}
	e.sounds = beside(c, func(c *rustle.Call) ([]sound, error) {
		// Closed on every path: a span without audio must not keep the frames waiting.
		defer close(e.moments)
		return e.listen(c, record, start, end)
	})
	return e
}

// strikeRise is how far, in dB, a sound stands out to move a frame to it or to be listed
// without a name.
const strikeRise = 20

// listen says what is heard in [start, end) besides words. Each sound keeps its own start
// and end, so those that overlap stay apart.
func (e *ears) listen(c *rustle.Call, record *rustle.Record, start, end float64) ([]sound, error) {
	key := fmt.Sprintf("sounds-25-%d-%d-%d.json", mediaRevision(record), milliseconds(start), milliseconds(end))
	var known heardSpan
	if c.Cache.ReadJSON(record.Key, key, &known) {
		e.moments <- known.Moments
		return e.compare(c, record, &known, nil), nil
	}
	track, err := soundOf(c, record, start, end)
	if err != nil {
		return nil, err
	}
	mono := track.within(track.mono, start, end)
	if len(mono) == 0 {
		return nil, rustle.Fail("No decodable audio exists in this span.", "NO_AUDIO", "Pass a span inside the media.")
	}
	audio := &acoustics.Audio{Rate: hearing.Rate, Mix: mono, Channels: [][]float32{mono}}
	if len(track.sides) == 2 {
		audio.Channels = [][]float32{track.within(track.sides[0], start, end), track.within(track.sides[1], start, end)}
	}
	coarse := beside(c, func(c *rustle.Call) (*hearing.Analysis, error) { return track.score(c.Ctx, &track.master) })
	fine := beside(c, func(c *rustle.Call) ([][]float32, error) { return track.heard(c.Ctx) })
	strikes, stretches := track.attacks(start, end)
	for _, s := range strikes {
		if s.Rise >= strikeRise {
			known.Moments = append(known.Moments, start+s.At)
		}
	}
	e.moments <- known.Moments
	measured := beside(c, func(c *rustle.Call) (measurements, error) {
		return measure(audio, stretches), nil
	})
	timed := <-fine
	if timed.err != nil {
		return nil, timed.err
	}
	turns := beside(c, func(c *rustle.Call) ([]sound, error) {
		steps := timed.value
		if steps != nil {
			first := min(len(steps), int(math.Round((start-track.from)/hearing.StepSeconds)))
			steps = steps[first:][:min(len(steps)-first, (len(mono)+hearing.StepSamples-1)/hearing.StepSamples)]
		}
		return takingTurns(c, record, mono, steps, start)
	})
	scored := <-coarse
	if scored.err != nil {
		return nil, scored.err
	}
	known.Evidence = track.observations(start, end)
	report, err := hearing.Listen(c.Ctx, track.mono, hearing.Options{Steps: timed.value, Master: scored.value, Offset: track.from, MaxEvents: math.MaxInt})
	if err != nil {
		return nil, err
	}
	details := <-measured
	if details.err != nil {
		return nil, details.err
	}
	known.Evidence = audio.Detail(known.Evidence)
	known.Sounds = named(audio, report.Within(start, end), strikes, start, details.value, known.Evidence)
	// Who talks is worth having, and nothing to fail for.
	known.Sounds = append(known.Sounds, (<-turns).value...)
	_ = c.Cache.WriteJSON(record.Key, key, known)
	return e.compare(c, record, &known, track), nil
}

// maxUnnamed is how many sudden sounds nobody could name are listed, the sharpest first.
const maxUnnamed = 12

// Measurements that do not depend on names run alongside the models.
type measurements struct {
	tones     []acoustics.Tone
	stretches []acoustics.Stretch
	messages  map[string][]acoustics.Signal
}

func measure(audio *acoustics.Audio, stretches []acoustics.Stretch) measurements {
	return measurements{audio.Tones(), stretches, map[string][]acoustics.Signal{"Morse code": audio.Morse(), "phone keys": audio.Keys()}}
}

// named is a line for each sound recognised, with what was measured about it, and for the
// sudden ones that weren't: when something struck is worth knowing without knowing what.
func named(audio *acoustics.Audio, events []hearing.Event, strikes []acoustics.Strike, offset float64, measured measurements, evidence acoustics.Evidence) []sound {
	var out []sound
	line := func(s acoustics.Sound, speech bool) {
		s.Start, s.End = s.Start+offset, s.End+offset
		out = append(out, sound{At: s.Start, Line: "[" + acoustics.Timeline([]acoustics.Sound{s}) + "]", Speech: speech})
	}
	isolated := evidence.Isolated()
	tones := toned(measured.tones, events)
	// A message in tones is worth more than the tones.
	messages := measured.messages
	for _, name := range []string{"Morse code", "phone keys"} {
		for _, m := range messages[name] {
			line(acoustics.Sound{Label: name + " " + strconv.Quote(m.Text), Start: m.Start, End: m.End}, false)
			events = slices.DeleteFunc(slices.Clone(events), func(e hearing.Event) bool {
				return e.Kind != "speech" && e.Kind != "music" && e.Start > m.Start-0.5 && e.End < m.End+0.5
			})
			tones = slices.DeleteFunc(tones, func(c []acoustics.Tone) bool { return c[0].Start > m.Start-0.5 && c[0].End < m.End+0.5 })
			inside := func(s acoustics.Strike) bool { return s.At > m.Start-0.1 && s.At < m.End+0.1 }
			strikes = slices.DeleteFunc(slices.Clone(strikes), inside)
			isolated = slices.DeleteFunc(isolated, inside)
		}
	}
	// That there is a tone says nothing where one was measured.
	events = slices.DeleteFunc(slices.Clone(events), func(e hearing.Event) bool {
		return strings.HasPrefix(e.Sound, "tone") && slices.ContainsFunc(tones, func(c []acoustics.Tone) bool {
			return c[0].Shape != acoustics.Steady && c[0].Start < e.Start+0.3 && c[0].End > e.End-0.3
		})
	})
	for i, e := range events {
		// Two names for one stretch of sound are one sound the models can't settle on. The
		// surer name leads.
		if slices.ContainsFunc(events[:i], func(o hearing.Event) bool { return sameSpan(o, e) }) {
			continue
		}
		var also []string
		if e.Or != "" {
			also = append(also, e.Or)
		}
		for _, o := range events[i+1:] {
			if sameSpan(e, o) {
				if o.Confidence > e.Confidence {
					e, o = o, e
				}
				// A long list of names says less than a short one.
				if len(also) < 2 && o.Sound != e.Sound && !slices.Contains(also, o.Sound) {
					also = append(also, o.Sound)
				}
			}
		}
		label := e.Sound
		if len(e.Details) > 0 {
			label += ": " + strings.Join(e.Details, "/")
		}
		if len(also) > 0 {
			label += " or " + strings.Join(also, " or ")
		}
		// A short event can start a coarse model step before the
		// attack. Keep one time when the mix clearly singles it out.
		start := e.Start
		if e.End-e.Start < 1 && e.Kind != "music" && e.Kind != "speech" {
			if at, ok := acoustics.Attack(isolated, start, .16); ok && at > start && at < e.End {
				start = at
			}
		}
		s := audio.Describe(label, start, e.End, strikes)
		s.Guess = !e.Likely
		if s.Guess {
			// One question mark covers a guessed kind of a guessed sound.
			s.Label = strings.ReplaceAll(s.Label, "?", "")
		}
		// Beats and syllables strike too, and their count says nothing.
		if e.Kind == "music" || e.Kind == "speech" {
			s.Strikes, s.Every = 0, 0
		} else {
			for _, c := range tones {
				t := c[0]
				if !makes(t, e) {
					continue
				}
				if s.Pitch == "" {
					s.Hz, s.Pitch = 0, acoustics.Pitch(c)
					// Beeps are counted best by their tone, and what glides is timed best by it.
					if t.Strikes >= 3 {
						s.Start, s.End, s.Strikes, s.Every = t.Start, t.End, t.Strikes, t.Every
					} else if t.Shape != acoustics.Steady {
						s.Start, s.End, s.Strikes, s.Every = min(s.Start, t.Start), max(s.End, t.End), 0, 0
					}
					switch {
					case e.Kind == "siren" && t.Shape != acoustics.Wavering && t.Strikes == 1:
						// A siren wails or changes its note. What only climbs may be anything.
						s.Guess = true
					case e.Kind == "alarm" && t.Strikes >= 3:
						// The names of alarms are guesses at where such beeps come from.
						s.Label = "beeps or " + s.Label
					}
				}
			}
			tones = slices.DeleteFunc(tones, func(c []acoustics.Tone) bool { return makes(c[0], e) })
			if e.Kind == "bell" && audio.Several(e.Start, e.End) {
				s.Label += " (several, of different pitch)"
			}
		}
		if s.Pitch == "" && e.Kind != "speech" && s.End-s.Start < 0.6 {
			s.Pitch = swoop(audio, s.Start)
		}
		line(s, e.Sound == "speech")
	}
	// A short steady tone within something named is mostly a part of it: a crow, a squeal.
	// Several together are a horn or a chime of their own.
	tones = slices.DeleteFunc(tones, func(c []acoustics.Tone) bool {
		t := c[0]
		return len(c) == 1 && t.Shape == acoustics.Steady && t.Strikes < 3 && t.End-t.Start < 1.5 && slices.ContainsFunc(events, func(e hearing.Event) bool {
			return e.Likely && e.Kind != "speech" && math.Min(t.End, e.End)-math.Max(t.Start, e.Start) > 0.8*(t.End-t.Start)
		})
	})
	taken := func(start, end float64) bool { return covered(events, start, end) >= 0.4*(end-start) }
	slices.SortStableFunc(tones, func(a, b []acoustics.Tone) int { return cmp.Compare(b[0].Above, a[0].Above) })
	tones = tones[:min(len(tones), maxTones)]
	for _, c := range tones {
		t := c[0]
		s := acoustics.Sound{Label: "tone", Start: t.Start, End: t.End, Pitch: acoustics.Pitch(c)}
		if t.Shape == acoustics.Steady {
			s.Strikes, s.Every = t.Strikes, t.Every
		}
		line(s, false)
	}
	var stretches []acoustics.Stretch
	for _, s := range measured.stretches {
		read := func(m acoustics.Signal) bool { return s.Start > m.Start-0.5 && s.End < m.End+0.5 }
		if !taken(s.Start, s.End) && !slices.ContainsFunc(messages["Morse code"], read) && !slices.ContainsFunc(messages["phone keys"], read) && !slices.ContainsFunc(tones, func(c []acoustics.Tone) bool {
			return math.Min(c[0].End, s.End)-math.Max(c[0].Start, s.Start) > 0.4*(s.End-s.Start)
		}) {
			stretches = append(stretches, s)
		}
	}
	// The longest matter most.
	slices.SortStableFunc(stretches, func(a, b acoustics.Stretch) int { return cmp.Compare(b.End-b.Start, a.End-a.Start) })
	stretches = stretches[:min(len(stretches), maxUnnamed)]
	slices.SortFunc(stretches, func(a, b acoustics.Stretch) int { return cmp.Compare(a.Start, b.Start) })
	// The same description can fit unrelated sounds. Only the acoustic
	// comparison may connect them, including when a name was uncertain.
	for _, s := range stretches {
		line(acoustics.Sound{Label: "unknown sound: " + audio.Texture(s.Start, s.End), Start: s.Start, End: s.End}, false)
	}
	var unnamed []acoustics.Strike
	for _, s := range strikes {
		if s.Rise >= strikeRise && !explained(s.At, events) && !slices.ContainsFunc(stretches, func(l acoustics.Stretch) bool { return s.At > l.Start-0.15 && s.At < l.End }) &&
			!slices.ContainsFunc(tones, func(c []acoustics.Tone) bool { return s.At > c[0].Start-0.15 && s.At < c[0].End }) {
			unnamed = append(unnamed, s)
		}
	}
	// A broad guess can span an isolated attack without locating it.
	// Preserve the measured start even when the sound has no name.
	for _, s := range isolated {
		at := offset + s.At
		if !slices.ContainsFunc(unnamed, func(u acoustics.Strike) bool { return math.Abs(u.At-s.At) < .08 }) &&
			!slices.ContainsFunc(out, func(o sound) bool { return math.Abs(o.At-at) < .08 }) &&
			!slices.ContainsFunc(events, func(e hearing.Event) bool {
				return e.Likely && (e.Kind == "speech" || e.Kind == "music") && s.At > e.Start-.1 && s.At < e.End+.1
			}) {
			unnamed = append(unnamed, s)
		}
	}
	slices.SortFunc(unnamed, func(a, b acoustics.Strike) int { return cmp.Compare(b.Rise, a.Rise) })
	unnamed = unnamed[:min(len(unnamed), maxUnnamed)]
	for _, s := range unnamed {
		line(acoustics.Sound{Label: strings.Join(strings.Fields("sudden "+audio.Colour(s.At)+" sound"), " "), Start: s.At, End: s.At, Pitch: swoop(audio, s.At)}, false)
	}
	// Something can always be said of what is audible.
	if length := audio.Seconds(); len(out) == 0 && audio.Audible() {
		line(acoustics.Sound{Label: "steady " + audio.Texture(0, length), Start: 0, End: length}, false)
	}
	return out
}

// swoop says where the pitch of a sudden sound runs, or nothing.
func swoop(audio *acoustics.Audio, at float64) string {
	from, to, ok := audio.Swoop(at)
	if !ok {
		return ""
	}
	return acoustics.Pitch([]acoustics.Tone{{From: from, To: to, Shape: map[bool]acoustics.Shape{true: acoustics.Rising, false: acoustics.Falling}[to > from]}})
}

// maxTones is how many tones without a name are listed, the clearest first.
const maxTones = 8

// toned are the tones that aren't a voice's or an instrument's, those that sound as one
// together.
func toned(tones []acoustics.Tone, events []hearing.Event) [][]acoustics.Tone {
	of := func(kinds ...string) []hearing.Event {
		return slices.DeleteFunc(slices.Clone(events), func(e hearing.Event) bool { return !slices.Contains(kinds, e.Kind) })
	}
	music, voices, singers := of("music", "singing"), of("speech", "shouting", "laughter", "crying"), of("bird", "insect", "bell", "animal")
	return acoustics.Chords(slices.DeleteFunc(tones, func(t acoustics.Tone) bool {
		length := t.End - t.Start
		return covered(music, t.Start, t.End) > 0.3*length || t.Voice() && covered(voices, t.Start, t.End) > 0.3*length ||
			// Birds and bells are full of tones, which their names say already.
			t.Strikes < 3 && covered(singers, t.Start, t.End) > 0.5*length
	}))
}

// makes is whether a tone is what an event heard: the two mostly share their time, or the
// tone is a good part of it.
func makes(t acoustics.Tone, e hearing.Event) bool {
	if e.Kind == "speech" || e.Kind == "music" {
		return false
	}
	shared := math.Min(t.End, e.End) - math.Max(t.Start, e.Start)
	return shared > 0.45*(math.Max(t.End, e.End)-math.Min(t.Start, e.Start)) || shared > 0.9*(t.End-t.Start) && 3*shared > e.End-e.Start
}

// covered is how many seconds of [start, end) the events fill.
func covered(events []hearing.Event, start, end float64) float64 {
	sum := 0.0
	at := start
	for _, e := range slices.SortedFunc(slices.Values(events), func(a, b hearing.Event) int { return cmp.Compare(a.Start, b.Start) }) {
		if from, to := math.Max(at, e.Start), math.Min(end, e.End); to > from {
			sum, at = sum+to-from, to
		}
	}
	return sum
}

// sameSpan is whether two events start and end together. Music and talk are never another
// sound's second name.
func sameSpan(a, b hearing.Event) bool {
	apart := func(e hearing.Event) bool { return e.Sound == "music" || e.Sound == "speech" }
	return !apart(a) && !apart(b) && math.Abs(a.Start-b.Start) < 0.1 && math.Abs(a.End-b.End) < 0.25
}

// explained is whether a named sound already accounts for a strike: words and beats are
// full of them, and most sounds begin with one.
func explained(at float64, events []hearing.Event) bool {
	for _, e := range events {
		if at > e.Start-0.1 && at < e.End+0.1 || math.Abs(at-e.Start) < 0.3 {
			return true
		}
	}
	return false
}

// toward moves each frame of a watch to the sharpest moment nearest it, within half the
// spacing, so a bang is shown as it happens and not up to a second later. Two frames never come
// closer than half the spacing, which would show one thing twice. No frame is added, so it costs no tokens. The frame after the moment is the one that shows it.
func (p *Plan) toward(moments []float64, step float64) *Plan {
	if p.FPS == 0 || len(moments) == 0 {
		return p
	}
	moved := *p
	moved.Times = slices.Clone(p.Times)
	half := 0.5 / p.FPS
	last := math.Inf(-1)
	for i, t := range p.Times {
		best := math.Inf(1)
		for _, m := range moments {
			if at := m + step; at >= p.Start && at < p.End-step && at > t-half && at <= t+half && at-last > half && math.Abs(at-t) < math.Abs(best-t) {
				best = at
			}
		}
		if !math.IsInf(best, 1) {
			moved.Times[i] = rustle.MS(best)
		}
		last = moved.Times[i]
	}
	return &moved
}

// unnamed is whether some of the sounds are only described.
func unnamed(sounds []sound, covered float64) bool {
	return slices.ContainsFunc(sounds, func(s sound) bool {
		return s.At < covered && (strings.HasPrefix(s.Line, "[tone ") || strings.HasPrefix(s.Line, "[unknown sound") || strings.HasPrefix(s.Line, "[steady "))
	})
}

// matching is the sounds a query names, "a|b" being either. Agents search for a bark as they
// do for a word.
func matching(sounds []sound, query string) []sound {
	var out []sound
	for _, s := range sounds {
		if s.Relation {
			continue
		}
		for _, term := range strings.Split(strings.ToLower(query), "|") {
			if term = strings.TrimSpace(term); term != "" && strings.Contains(strings.ToLower(s.Line), term) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// turnReach is how far, in seconds, a change of voice is moved to the line it begins.
const turnReach = 1.0

// besideWords adds sounds to the lines of speech, in time order. The transcript already
// has the talking, so "speech" is dropped when there is one. Sounds past covered belong to
// the next call. A frame moved to a sound comes up to two frame steps after its start, and
// the sound belongs with it.
func besideWords(said *spoken, sounds []sound, covered, step float64) *spoken {
	heard := &spoken{}
	if said != nil {
		*heard = *said
	}
	talking := len(heard.lines) > 0
	type entry struct {
		at   float64
		line string
		turn bool
	}
	var all []entry
	for i, line := range heard.lines {
		all = append(all, entry{heard.at[i], line, false})
	}
	for _, s := range sounds {
		if s.At < covered && s.Turn {
			at := s.At
			for i, near := 0, turnReach; i < len(heard.at); i++ {
				if off := math.Abs(heard.at[i] - s.At); off < near {
					at, near = heard.at[i], off
				}
			}
			all = append(all, entry{math.Min(at, covered), s.Line, true})
		} else if s.At < covered && !(s.Speech && talking) {
			all = append(all, entry{math.Min(s.At+2*step, covered), s.Line, false})
		}
	}
	sort.SliceStable(all, func(i, k int) bool {
		return all[i].at < all[k].at || all[i].at == all[k].at && all[i].turn && !all[k].turn
	})
	heard.lines, heard.at = nil, slices.Grow([]float64(nil), len(all))
	for _, e := range all {
		heard.lines, heard.at = append(heard.lines, e.line), append(heard.at, e.at)
	}
	return heard
}
