package hearing

import (
	"context"
	_ "embed"
	"math"
	"runtime"
	"slices"
	"sync"
)

// Who is talking: the first layers of the letter model hold how a voice sounds as well as
// what it says. A small network on them and on the spectrogram (scripts/hearing) makes
// voiceSize numbers of any stretch of speech, close together when one person said both.
// Stretches are then sorted into voices, which are told apart, not recognised: nobody is
// identified.
const (
	voiceLayers = 2
	voiceWide   = 160
	voiceMore   = 2 * voiceWide
	voicePool   = 128
	voiceSize   = 96
	voiceBlocks = 3
	voiceTaps   = 9
	// A voice is judged over voiceWindow seconds, every voiceHop.
	voiceWindow, voiceHop = 1.6, 0.4
	// voiceAlike is how close two stretches of one voice are, by the cosine.
	voiceAlike = 0.54
	// Somebody heard for less than voiceLeast seconds in all is not told apart from the rest:
	// a cough or two voices at once would each be a person.
	voiceLeast = 3.0
	// voiceKnown is how many stretches a voice met before counts for, so that the first few
	// taken for it in another part don't make it somebody else's.
	voiceKnown = 10
	// voiceSwitch is how much better another voice must fit before a turn is believed.
	voiceSwitch = 2.5
)

//go:embed weights/voices.bin
var voiceWeights []byte

type voiceNetwork struct {
	letters, spectrum product
	blocks            [voiceBlocks]voiceBlock
	last              norm
	out, gather       product
}

// voiceBlock looks around each moment, every block further, and adds what it makes of that.
type voiceBlock struct {
	taps, bias    []float32 // voiceTaps for each channel
	level         norm
	widen, narrow product
}

var voiceNet = sync.OnceValue(func() *voiceNetwork {
	r := &tensors{file: voiceWeights}
	matrix := func(out, in int) (p product) {
		q := r.quarter(out, in)
		q.unpack(&p.weights)
		p.bias = q.bias
		return p
	}
	n := &voiceNetwork{letters: matrix(voiceWide, lettersDim), spectrum: matrix(voiceWide, lettersFrames*lettersBands)}
	for i := range n.blocks {
		n.blocks[i] = voiceBlock{
			taps: r.halves(voiceWide * voiceTaps), bias: r.halves(voiceWide),
			level: norm{r.halves(voiceWide), r.halves(voiceWide)},
			widen: matrix(voiceMore, voiceWide), narrow: matrix(voiceWide, voiceMore),
		}
	}
	n.last = norm{r.halves(voiceWide), r.halves(voiceWide)}
	n.out, n.gather = matrix(voicePool+1, voiceWide), matrix(voiceSize, 2*voicePool)
	return n
})

// frames is what every step says of the voice, and in the last channel how much it says.
func (n *voiceNetwork) frames(p *letterPiece, s *letterSpace) []float32 {
	size := p.steps * voiceWide
	x, y, more := make([]float32, size), make([]float32, size), make([]float32, p.steps*voiceMore)
	n.letters.apply(x, p.x, p.steps, s)
	// The last step's rows may run past the end of the sound.
	mel := make([]float32, p.steps*lettersFrames*lettersBands)
	copy(mel, p.mel)
	n.spectrum.apply(y, mel, p.steps, s)
	for i, v := range y {
		x[i] += v
	}
	silu(x)
	for i := range n.blocks {
		b := &n.blocks[i]
		for t := range p.steps {
			row := y[t*voiceWide:][:voiceWide]
			copy(row, b.bias)
			for k := range voiceTaps {
				if from := t + (k-voiceTaps/2)*(i+1); from >= 0 && from < p.steps {
					for c, v := range x[from*voiceWide:][:voiceWide] {
						row[c] += v * b.taps[c*voiceTaps+k]
					}
				}
			}
			b.level.level(row, row)
		}
		b.widen.apply(more, y, p.steps, s)
		silu(more)
		b.narrow.apply(y, more, p.steps, s)
		for i, v := range y {
			x[i] += v
		}
	}
	for t := range p.steps {
		row := x[t*voiceWide:][:voiceWide]
		n.last.level(row, row)
	}
	out := make([]float32, p.steps*(voicePool+1))
	n.out.apply(out, x, p.steps, s)
	return out
}

// Voice is how somebody sounds.
type Voice [voiceSize]float32

func (v *Voice) alike(w *Voice) float64 {
	sum := float32(0)
	for i, a := range v {
		sum += a * w[i]
	}
	return float64(sum)
}

func (v *Voice) unit() {
	sum := float32(0)
	for _, a := range v {
		sum += a * a
	}
	scale := float32(1 / math.Sqrt(float64(sum)+1e-12))
	for i := range v {
		v[i] *= scale
	}
}

// pool sums up steps [first, last) of frames.
func (n *voiceNetwork) pool(frames []float32, first, last int, s *letterSpace) (v Voice) {
	const wide = voicePool + 1
	most := float32(math.Inf(-1))
	for t := first; t < last; t++ {
		most = max(most, frames[t*wide+voicePool])
	}
	var both [2 * voicePool]float32
	mean, square, total := both[:voicePool], both[voicePool:], float32(0)
	for t := first; t < last; t++ {
		row := frames[t*wide:][:wide]
		w := exp(row[voicePool] - most)
		total += w
		for i, a := range row[:voicePool] {
			mean[i] += w * a
			square[i] += w * a * a
		}
	}
	for i := range mean {
		mean[i] /= total
		square[i] = float32(math.Sqrt(float64(max(square[i]/total-mean[i]*mean[i], 1e-4))))
	}
	n.gather.apply(v[:], both[:], 1, s)
	v.unit()
	return v
}

// Turn is where a voice begins to talk, after another or for the first time.
type Turn struct {
	At    float64
	Voice int
}

// Speakers is how the speech in a recording sounds, moment by moment.
type Speakers []stretch

// Hear listens to how the speech in pcm (mono, Rate) sounds. fine is what Steps made of pcm,
// or nil.
func Hear(ctx context.Context, pcm []float32, fine [][]float32, workers int) (Speakers, error) {
	level := levels(pcm)
	if len(pcm) == 0 || slices.Max(level) < silentBelow {
		return nil, ctx.Err()
	}
	if workers <= 0 {
		workers = max(1, runtime.GOMAXPROCS(0)/2)
	}
	if fine == nil {
		var err error
		if fine, err = stepwise(ctx, pcm, level, workers); err != nil {
			return nil, err
		}
	}
	pieces := cut(spoken(fine), level)
	var heard Speakers
	const together = 16
	for from := 0; from < len(pieces); from += together {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		some := pieces[from:min(len(pieces), from+together)]
		audio := make([][]float32, len(some))
		for i, p := range some {
			audio[i] = pcm[int(p.Start*Rate):min(int(p.End*Rate), len(pcm))]
		}
		r := lettersLoaded().listen(audio, 0, workers)
		for i := range voiceLayers {
			r.layer(i)
		}
		found := make([][]stretch, len(some))
		r.parallel(len(some), func(i int, s *letterSpace) {
			found[i] = stretches(voiceNet(), &r.pieces[i], some[i].Start, s)
		})
		for _, f := range found {
			heard = append(heard, f...)
		}
	}
	return heard, nil
}

// stretch is a moment of speech and the voice around it.
type stretch struct {
	start, end float64
	voice      Voice
}

func stretches(n *voiceNetwork, p *letterPiece, offset float64, s *letterSpace) (out []stretch) {
	frames := n.frames(p, s)
	size, hop := int(math.Round(voiceWindow/stepSeconds)), int(math.Round(voiceHop/stepSeconds))
	// Half a second is a word, too little to tell a voice by.
	if p.steps < size/3 {
		return nil
	}
	for at := 0; at < p.steps; at += hop {
		first, last := max(0, at+hop/2-size/2), min(p.steps, at+hop/2+(size+1)/2)
		out = append(out, stretch{offset + float64(at)*stepSeconds, offset + float64(min(at+hop, p.steps))*stepSeconds, n.pool(frames, first, last, s)})
	}
	return out
}

// crowd is stretches taken for one voice: their sum, whose cosine with another's is the mean
// over their pairs.
type crowd struct {
	sum   Voice
	time  float64
	count float64
	known int // which voice met before, or -1
}

func (c *crowd) alike(o *crowd) float64 { return c.sum.alike(&o.sum) / (c.count * o.count) }

func (c *crowd) mean() Voice {
	v := c.sum
	for i := range v {
		v[i] /= float32(c.count)
	}
	return v
}

// Sort tells who talks when: a turn for every change of voice. known are the voices met
// before, in other parts of the same recording. The voices returned begin with them, each
// now the better known for what was heard of it here.
func (heard Speakers) Sort(known []Voice) ([]Turn, []Voice) {
	if len(heard) == 0 {
		return nil, known
	}
	var crowds []*crowd
	for i := range known {
		c := &crowd{count: voiceKnown, time: voiceLeast, known: i}
		for k, v := range known[i] {
			c.sum[k] = voiceKnown * v
		}
		crowds = append(crowds, c)
	}
	// Neighbours that plainly are one voice begin together, which leaves few enough to
	// compare each with each.
	for i := range heard {
		h := &heard[i]
		one := &crowd{sum: h.voice, count: 1, time: h.end - h.start, known: -1}
		if k := len(crowds) - 1; k >= len(known) && h.start-heard[i-1].end < 0.1 && crowds[k].count < 8 && crowds[k].alike(one) > voiceAlike+0.2 {
			crowds[k].join(one)
			continue
		}
		crowds = append(crowds, one)
	}
	for {
		best, a, b := voiceAlike, -1, -1
		for i := range crowds {
			for k := i + 1; k < len(crowds); k++ {
				if crowds[i].known >= 0 && crowds[k].known >= 0 {
					continue
				}
				if alike := crowds[i].alike(crowds[k]); alike > best {
					best, a, b = alike, i, k
				}
			}
		}
		if a < 0 {
			break
		}
		crowds[a].join(crowds[b])
		crowds = slices.Delete(crowds, b, b+1)
	}
	crowds = slices.DeleteFunc(crowds, func(c *crowd) bool { return c.known < 0 && c.time < voiceLeast })
	if len(crowds) == 0 {
		return nil, known
	}
	middles := make([]Voice, len(crowds))
	for i, c := range crowds {
		middles[i] = c.sum
		middles[i].unit()
	}
	path := follow(heard, middles)
	// A voice is remembered as the mean of its stretches, not brought to length one: how much
	// shorter it is says how much they differ, and without that two people pass for one.
	all := slices.Clone(known)
	number := make([]int, len(crowds))
	for i, c := range crowds {
		if number[i] = c.known; c.known >= 0 {
			all[c.known] = c.mean()
		}
	}
	// New voices get their numbers in the order they first speak.
	var turns []Turn
	last := -1
	for i, v := range path {
		if number[v] < 0 {
			number[v] = len(all)
			all = append(all, crowds[v].mean())
		}
		if number[v] != last {
			last = number[v]
			turns = append(turns, Turn{heard[i].start, last})
		}
	}
	return turns, all
}

func (c *crowd) join(o *crowd) {
	for i, v := range o.sum {
		c.sum[i] += v
	}
	c.count, c.time = c.count+o.count, c.time+o.time
	c.known = max(c.known, o.known)
}

// follow is the likeliest voice of each stretch, where every change of voice costs
// something: less after a pause, which is where people take turns.
func follow(heard []stretch, voices []Voice) []int {
	score := make([]float64, len(voices))
	from := make([][]int, len(heard))
	for i := range heard {
		cost := voiceSwitch
		if i > 0 && heard[i].start-heard[i-1].end > 0.2 {
			cost /= 2
		}
		best := 0
		for v := range voices {
			if score[v] > score[best] {
				best = v
			}
		}
		next := make([]float64, len(voices))
		from[i] = make([]int, len(voices))
		for v := range voices {
			next[v], from[i][v] = score[v], v
			if i > 0 && score[best]-cost > score[v] {
				next[v], from[i][v] = score[best]-cost, best
			}
			next[v] += heard[i].voice.alike(&voices[v])
		}
		score = next
	}
	at := 0
	for v := range voices {
		if score[v] > score[at] {
			at = v
		}
	}
	path := make([]int, len(heard))
	for i := len(heard) - 1; i >= 0; i-- {
		path[i] = at
		at = from[i][at]
	}
	return path
}
