package hearing

import (
	"context"
	"math"
	"slices"
)

// Each detector has a different front end and clock. Both run on the same
// mono samples, with 2.24 s or more in common between neighbouring passes.
type detector struct {
	frames, width, limit, stride, answers int
	front                                 func() *front
}

var (
	master = detector{patch, passColumns, maxPatches, passEvery, answers, frontEnd}
	timing = detector{4, fineSteps, fineSteps, passEvery * patch / 4, fineLabels, fineFront}
)

// Analysis holds the observations made before anything is named. A published
// analysis, including every row of Steps, is read-only.
type Analysis struct {
	Steps [][]float32
	model *detector
	mel   []float32
	lead  int   // number of 10 ms frames before the first sample
	start int64 // first sample on the recording's clock
}

// Spectrum is the unlabelled input retained by Analyze. Every 10 ms it holds one
// row of bands. The caller must not change the returned slice.
func (a *Analysis) Spectrum() ([]float32, int) {
	bands := a.model.front().bands
	return a.mel[min(a.lead*bands, len(a.mel)):], bands
}

// column maps a 40 ms timing step to the Soundmaster row covering it.
func (a *Analysis) column(t int) int { return (a.lead + t*4) / patch }

// Spectrum measures a short piece of audio without running the network.
func Spectrum(pcm []float32) ([]float32, int) {
	return frontEnd().spectrogram(pcm, 0, (len(pcm)+hop-1)/hop), melBands
}

type pass struct {
	first, width int // columns, relative to the start of this analysis
	scores       [][]float32
}

// A ten-second clip has 63 Soundmaster columns. The position table fits
// them all. Taking two passes over the same 61 columns doubled its cost.
// Within longer clips land on a recording-wide grid so overlapping requests
// share context. Each end still gets a complete pass.
func (d *detector) windows(columns int, start int64) []pass {
	if columns <= d.limit {
		return []pass{{width: max(d.width, columns)}}
	}
	out := []pass{{width: d.width}}
	last := columns - d.width
	first := d.stride - int(start/int64(d.frames*hop)%int64(d.stride))
	for ; first < last; first += d.stride {
		out = append(out, pass{first: first, width: d.width})
	}
	return append(out, pass{first: last, width: d.width})
}

func (a *Analysis) input(p pass) []float32 {
	n := a.model.frames * a.model.front().bands
	return a.mel[p.first*n : (p.first+p.width)*n]
}

// Analyze hears 16 kHz mono with Soundmaster. Start is a sample index.
// Reuse is optional and cannot change the answers.
func Analyze(ctx context.Context, pcm []float32, start int64, cache *PassCache, workers int) (*Analysis, error) {
	return master.analyze(ctx, pcm, levels(pcm), start, cache, workers)
}

// Timing is the 40 ms detector shared with transcription and speaker tracking.
func Timing(ctx context.Context, pcm []float32, start int64, cache *PassCache, workers int) (*Analysis, error) {
	return timing.analyze(ctx, pcm, levels(pcm), start, cache, workers)
}

func stepwise(ctx context.Context, pcm []float32, level []float64, workers int) ([][]float32, error) {
	a, err := timing.analyze(ctx, pcm, level, 0, nil, workers)
	if err != nil {
		return nil, err
	}
	return a.Steps, nil
}

func (d *detector) analyze(ctx context.Context, pcm []float32, level []float64, start int64, cache *PassCache, workers int) (*Analysis, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a := &Analysis{start: start, model: d}
	if len(level) == 0 || slices.Max(level) < silentBelow {
		return a, nil
	}
	// A seek at 11 seconds, for example, falls three timing steps into
	// a Soundmaster column. Pad to that column's beginning instead of
	// moving every interior pass off the original recording's grid.
	samples := d.frames * hop
	a.lead = int(start / hop % int64(d.frames))
	a.start -= int64(a.lead * hop)
	columns := (a.lead*hop + len(pcm) + samples - 1) / samples
	passes := d.windows(columns, a.start)
	a.mel = d.front().spectrogram(pcm, -a.lead, max(columns, d.width)*d.frames-a.lead)
	var work []int
	keys := make([]passKey, len(passes))
	for i := range passes {
		p := &passes[i]
		if silent(level, p.first*d.frames-a.lead, (p.first+p.width)*d.frames-a.lead) {
			continue
		}
		if cache != nil {
			keys[i] = a.key(*p)
			p.scores = cache.get(keys[i])
		}
		if p.scores == nil {
			work = append(work, i)
		}
	}
	if d == &timing {
		parallel(ctx, len(work), workers, newFineSpace, func(i int, w *fineSpace) {
			p := &passes[work[i]]
			p.scores = fineLoaded().scores(a.input(*p), w)
		})
	} else {
		parallel(ctx, len(work), workers, newWorkspace, func(i int, w *workspace) {
			p := &passes[work[i]]
			scores := loaded().scores(a.input(*p), p.width, w)
			p.scores = make([][]float32, p.width)
			for j := range p.scores {
				p.scores[j] = scores[j*answers:][:answers:answers]
			}
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cache != nil {
		for _, i := range work {
			cache.put(keys[i], passes[i].scores)
		}
	}
	// Only Soundmaster's spectrum is used after scoring. At ten
	// minutes the timing model's input alone is another 31 MB.
	if d == &timing {
		a.mel = nil
	}
	// Most columns have just one estimate. Only allocate a new row at a
	// join, where the estimates are combined by their root mean square.
	a.Steps = make([][]float32, columns)
	counts := make([]int, columns)
	for _, p := range passes {
		if p.scores == nil {
			continue
		}
		for t := p.first; t < min(columns, p.first+p.width); t++ {
			row := p.scores[t-p.first]
			if counts[t] == 0 {
				a.Steps[t] = row
			} else {
				if counts[t] == 1 {
					sum := make([]float32, d.answers)
					for k, v := range a.Steps[t] {
						sum[k] = v * v
					}
					a.Steps[t] = sum
				}
				for k, v := range row {
					a.Steps[t][k] += float32(v * v)
				}
			}
			counts[t]++
		}
	}
	nothing := make([]float32, d.answers)
	for t, n := range counts {
		if n == 0 || silent(level, t*d.frames-a.lead, (t+1)*d.frames-a.lead) {
			a.Steps[t] = nothing
		} else if n > 1 {
			for k, v := range a.Steps[t] {
				a.Steps[t][k] = float32(math.Sqrt(float64(v / float32(n))))
			}
		}
	}
	return a, nil
}
