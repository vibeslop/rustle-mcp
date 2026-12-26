package hearing

import (
	_ "embed"
	"math"
)

// fmn10+tf-256 scores 447 labels every 40 ms to refine the timing of events.
const (
	fineBands  = 128
	fineFrames = 1000 // one pass is always 10 s, what it was trained on
	fineSteps  = fineFrames / 4
	// fineSeconds is the time one row of scores covers.
	fineSeconds = StepSamples / float64(Rate)
	fineLabels  = 447

	fineDim       = 256
	fineHeads     = 8
	fineHeadDim   = fineDim / fineHeads
	fineHidden    = 4 * fineDim
	fineEmbedding = 960
)

//go:embed weights/fmn10.bin
var fineFile []byte

// pointwise is a convolution over channels alone, or any product with an activation after.
type pointwise struct {
	weights packed
	bias    []float32
}

// depthwiseLayer moves a window of size x size over time and frequency, a kernel per channel.
type depthwiseLayer struct {
	size, strideF, strideT int
	bias                   []float32
	// taps holds, for each output band, the window's part that lies within the bands.
	// Bands in the middle share one.
	taps []*taps
}

type taps struct {
	offsets []int
	weights []float32
}

// inverted is MobileNet's block: widen the channels, convolve each, weigh them by how loud
// each is over the whole pass (squeeze), and narrow them again.
type inverted struct {
	widen          *pointwise
	depthwise      depthwiseLayer
	squeeze        [2]*pointwise
	narrow         pointwise
	in, wide, out  int // channels, rounded up to whole lanes
	bandsIn, bands int
	swish, add     bool
}

type fineBlock struct {
	norm1   []float32
	qkv     packed
	gates   linear
	project packed
	norm2   []float32
	expand  linear
	reduce  linear
}

type fineNetwork struct {
	first  pointwise
	blocks [15]inverted
	last   pointwise
	embed  linear
	layers [2]fineBlock
	norm   []float32
	head   linear
	// turn is the cosine and sine each pair of a query's values is rotated by at each step.
	turn [fineSteps][fineHeadDim / 2][2]float32
}

func padded(n int) int { return lanes(n) * kernelCols }

// pointwise reads a layer of out outputs, padded with zeros to whole lanes.
func (r *tensors) pointwise(out, in int) pointwise {
	var p pointwise
	p.weights = r.matrix(out, in)
	p.weights.n = padded(out)
	p.bias = make([]float32, padded(out))
	copy(p.bias, r.vector(out))
	return p
}

func (r *tensors) depthwise(size, channels, strideF, strideT, bandsIn, bandsOut int) depthwiseLayer {
	weights := r.vector(channels * size * size) // channel, frequency, time
	d := depthwiseLayer{size: size, strideF: strideF, strideT: strideT, bias: make([]float32, padded(channels))}
	copy(d.bias, r.vector(channels))
	known := map[[2]int]*taps{}
	for f := range bandsOut {
		at := f*strideF - size/2
		low, high := max(0, -at), min(size, bandsIn-at)
		t := known[[2]int{low, high}]
		if t == nil {
			t = &taps{}
			for dt := range size {
				for df := low; df < high; df++ {
					// From the first band the window covers, at its first time.
					t.offsets = append(t.offsets, (dt*bandsIn+df-low)*padded(channels))
				}
			}
			for lane := range lanes(channels) {
				for dt := range size {
					for df := low; df < high; df++ {
						for c := lane * kernelCols; c < (lane+1)*kernelCols; c++ {
							v := float32(0)
							if c < channels {
								v = weights[(c*size+df)*size+dt]
							}
							t.weights = append(t.weights, v)
						}
					}
				}
			}
			known[[2]int{low, high}] = t
		}
		d.taps = append(d.taps, t)
	}
	return d
}

func unpackFine(file []byte) *fineNetwork {
	r := &tensors{file: file}
	n := &fineNetwork{first: r.pointwise(16, 9)}
	bands, in := fineBands/2, 16
	for i, b := range [15]struct {
		size, wide, out  int
		squeeze          int
		swish            bool
		strideF, strideT int
	}{
		{3, 16, 16, 0, false, 1, 1},
		{3, 64, 24, 0, false, 2, 2},
		{3, 72, 24, 0, false, 2, 1},
		{5, 72, 40, 24, false, 1, 1},
		{5, 120, 40, 32, false, 1, 1},
		{5, 120, 40, 32, false, 2, 1},
		{3, 240, 80, 0, true, 1, 1},
		{3, 200, 80, 0, true, 2, 1},
		{3, 184, 80, 0, true, 1, 1},
		{3, 184, 80, 0, true, 1, 1},
		{3, 480, 112, 120, true, 2, 1},
		{3, 672, 112, 168, true, 1, 1},
		{5, 672, 160, 168, true, 1, 1},
		{5, 960, 160, 240, true, 1, 1},
		{5, 960, 160, 240, true, 2, 1},
	} {
		v := &n.blocks[i]
		*v = inverted{in: padded(in), wide: padded(b.wide), out: padded(b.out), bandsIn: bands, bands: (bands-1)/b.strideF + 1, swish: b.swish,
			add: in == b.out && b.strideF == 1 && b.strideT == 1}
		if b.wide != in {
			p := r.pointwise(b.wide, in)
			v.widen = &p
		}
		v.depthwise = r.depthwise(b.size, b.wide, b.strideF, b.strideT, v.bandsIn, v.bands)
		if b.squeeze > 0 {
			down := r.pointwise(b.squeeze, b.wide)
			up := r.pointwise(b.wide, b.squeeze)
			v.squeeze = [2]*pointwise{&down, &up}
		}
		v.narrow = r.pointwise(b.out, b.wide)
		bands, in = v.bands, b.out
	}
	n.last = r.pointwise(fineEmbedding, in)
	n.embed = r.linear(fineDim, fineEmbedding)
	for i := range n.layers {
		l := &n.layers[i]
		l.norm1 = r.vector(fineDim)
		l.qkv = r.matrix(3*fineDim, fineDim)
		l.gates = r.linear(fineHeads, fineDim)
		l.project = r.matrix(fineDim, fineDim)
		l.norm2 = r.vector(fineDim)
		l.expand = r.linear(fineHidden, fineDim)
		l.reduce = r.linear(fineDim, fineHidden)
	}
	n.norm = r.vector(fineDim)
	n.head = r.linear(fineLabels, fineDim)
	for t := range n.turn {
		for i := range n.turn[t] {
			angle := float64(t) * math.Pow(10000, -2*float64(i)/fineHeadDim)
			n.turn[t][i] = [2]float32{float32(math.Cos(angle)), float32(math.Sin(angle))}
		}
	}
	return n
}

// fineSpace is one pass's memory, reused between passes.
type fineSpace struct {
	x, y       []float32
	rows, deep []float32
	loud       []float32
	narrow     packed
	workspace
}

const (
	// batch is how many moments a block works on at a time, so that they stay in cache.
	batch = 8
	// mostWide is the widest block's channels over all bands; mostDeep the most values a
	// squeezed block keeps for the whole pass, and mostKept any block's output.
	mostWide = 64 * 64
	mostDeep = fineSteps * 16 * 128
	mostKept = 2 * fineSteps * 64 * 16
)

func newFineSpace() *fineSpace {
	s := &fineSpace{x: make([]float32, mostKept), y: make([]float32, mostKept), rows: make([]float32, (2*batch+4)*mostWide),
		deep: make([]float32, mostDeep), loud: make([]float32, fineEmbedding)}
	s.attention = make([]float32, fineSteps*fineSteps)
	s.workspace.qkv = make([]float32, fineSteps*3*fineDim)
	s.hidden = make([]float32, fineSteps*fineHidden)
	return s
}

// finish adds the bias to rows of x and applies the activation.
func finish(x, bias []float32, rows int, hard bool) {
	n := len(bias)
	for r := range rows {
		if hard {
			swish(n/kernelCols, &x[r*n], &bias[0])
		} else {
			relu(n/kernelCols, &x[r*n], &bias[0])
		}
	}
}

func plus(x, bias []float32, rows int) {
	n := len(bias)
	for r := range rows {
		add(n/kernelCols, &x[r*n], &bias[0])
	}
}

// apply runs the block over x, moments of bandsIn bands of in channels, and returns how
// many moments of y it made.
func (b *inverted) apply(y, x []float32, moments int, s *fineSpace) int {
	d := &b.depthwise
	reach := d.size / 2
	made := (moments-1)/d.strideT + 1
	rowIn, rowWide := b.bandsIn*b.in, b.bandsIn*b.wide
	rowDeep, rowOut := b.bands*b.wide, b.bands*b.out
	squeezed := b.squeeze[0] != nil
	loud := s.loud[:b.wide]
	clear(loud)
	step := batch / d.strideT
	// rows holds the widened moments from first on, as far as have.
	first, have := -reach, -reach
	for t := 0; t < made; t += step {
		count := min(step, made-t)
		from, to := t*d.strideT-reach, (t+count-1)*d.strideT+reach+1
		if from > first {
			copy(s.rows, s.rows[(from-first)*rowWide:(have-first)*rowWide])
			first = from
		}
		// Before and after the pass there is nothing.
		if have < 0 {
			clear(s.rows[(have-first)*rowWide : -first*rowWide])
			have = 0
		}
		if end := min(to, moments); end > have {
			part := s.rows[(have-first)*rowWide : (end-first)*rowWide]
			if b.widen == nil {
				copy(part, x[have*rowIn:end*rowIn])
			} else {
				positions := (end - have) * b.bandsIn
				s.scratch = multiply(part, b.wide, x[have*rowIn:], b.in, positions, &b.widen.weights, s.scratch)
				finish(part, b.widen.bias, positions, b.swish)
			}
			have = end
		}
		if to > have {
			clear(s.rows[(have-first)*rowWide : (to-first)*rowWide])
			have = to
		}
		deep := s.deep[:count*rowDeep]
		if squeezed {
			deep = s.deep[t*rowDeep : (t+count)*rowDeep]
		}
		for m := range count {
			row := s.rows[(m*d.strideT)*rowWide:]
			for f := range b.bands {
				taps := d.taps[f]
				at := max(0, f*d.strideF-reach) * b.wide
				depthwise(b.wide/kernelCols, len(taps.offsets), &taps.offsets[0], &row[at], &taps.weights[0], &deep[m*rowDeep+f*b.wide])
			}
		}
		positions := count * b.bands
		finish(deep, d.bias, positions, b.swish)
		if squeezed {
			for p := range positions {
				add(b.wide/kernelCols, &loud[0], &deep[p*b.wide])
			}
			continue
		}
		b.finish(y[t*rowOut:], x[t*rowIn:], deep, positions, &b.narrow.weights, s)
	}
	if !squeezed {
		return made
	}
	// Weighing the channels before narrowing them is the same as weighing the narrowing.
	for i := range loud {
		loud[i] /= float32(made * b.bands)
	}
	down, up := b.squeeze[0], b.squeeze[1]
	small, weigh := s.hidden[:down.weights.n], s.hidden[fineEmbedding:][:up.weights.n]
	s.scratch = multiply(small, len(small), loud, len(loud), 1, &down.weights, s.scratch)
	finish(small, down.bias, 1, false)
	s.scratch = multiply(weigh, len(weigh), small, len(small), 1, &up.weights, s.scratch)
	plus(weigh, up.bias, 1)
	s.narrow.reset(b.narrow.weights.k, b.narrow.weights.n)
	k := s.narrow.k
	for i := range k {
		v := float32(1 / (1 + math.Exp(-float64(weigh[i]))))
		for at := i * kernelCols; at < len(s.narrow.data); at += k * kernelCols {
			to, from := s.narrow.data[at:at+kernelCols], b.narrow.weights.data[at:at+kernelCols]
			for j, w := range from {
				to[j] = w * v
			}
		}
	}
	for t := 0; t < made; t += batch {
		count := min(batch, made-t)
		b.finish(y[t*rowOut:], x[t*rowIn:], s.deep[t*rowDeep:], count*b.bands, &s.narrow, s)
	}
	return made
}

// finish narrows positions of deep into y, and adds x where the block has a shortcut.
func (b *inverted) finish(y, x, deep []float32, positions int, by *packed, s *fineSpace) {
	s.scratch = multiply(y, b.out, deep, b.wide, positions, by, s.scratch)
	plus(y, b.narrow.bias, positions)
	if b.add {
		add(positions*b.out/kernelCols, &y[0], &x[0])
	}
}

// rms divides rows of x by their root mean square and weighs them into y.
func rms(y, x, gamma []float32) {
	for r := 0; r < len(x); r += fineDim {
		in, out := x[r:r+fineDim], y[r:r+fineDim]
		var sum float32
		for _, v := range in {
			sum += v * v
		}
		scale := float32(math.Sqrt(fineDim) / max(math.Sqrt(float64(sum)), 1e-12))
		for i, v := range in {
			out[i] = v * scale * gamma[i]
		}
	}
}

// scores runs the network over fineFrames rows of a spectrogram and returns every label's
// probability for each of fineSteps steps.
func (n *fineNetwork) scores(mel []float32, s *fineSpace) [][]float32 {
	const moments, positions = fineFrames / 2, fineBands / 2
	x, y := s.x, s.y
	// The first convolution steps by two both ways. Its nine inputs are gathered per
	// position, in the kernel's order: frequency, then time.
	raw := s.hidden[:positions*9]
	for t := range moments {
		clear(raw)
		for dt := range 3 {
			at := 2*t + dt - 1
			if at < 0 || at >= fineFrames {
				continue
			}
			row := mel[at*fineBands:][:fineBands]
			for df := range 3 {
				for p := range positions {
					if band := 2*p + df - 1; band >= 0 && band < fineBands {
						raw[p*9+df*3+dt] = row[band]
					}
				}
			}
		}
		out := x[t*positions*16:][:positions*16]
		s.scratch = multiply(out, 16, raw, 9, positions, &n.first.weights, s.scratch)
		finish(out, n.first.bias, positions, true)
	}
	count := moments
	for i := range n.blocks {
		count = n.blocks[i].apply(y, x, count, s)
		x, y = y, x
	}
	s.scratch = multiply(s.hidden, fineEmbedding, x, n.last.weights.k, fineSteps, &n.last.weights, s.scratch)
	finish(s.hidden, n.last.bias, fineSteps, true)
	x, y = x[:fineSteps*fineDim], y[:fineSteps*fineDim]
	n.embed.apply(x, s.hidden, fineSteps, &s.workspace)
	for i := range n.layers {
		n.layers[i].apply(x, y, &n.turn, s)
	}
	rms(y, x, n.norm)
	out := make([]float32, fineSteps*fineLabels)
	n.head.apply(out, y, fineSteps, &s.workspace)
	steps := make([][]float32, fineSteps)
	for t := range steps {
		steps[t] = out[t*fineLabels:][:fineLabels]
		for i, v := range steps[t] {
			steps[t][i] = float32(1 / (1 + math.Exp(-float64(v))))
		}
	}
	return steps
}

// apply adds what one transformer layer makes of x to it; y is scratch.
func (l *fineBlock) apply(x, y []float32, turn *[fineSteps][fineHeadDim / 2][2]float32, s *fineSpace) {
	rms(y, x, l.norm1)
	const width = 3 * fineDim
	qkv := s.workspace.qkv
	s.scratch = multiply(qkv, width, y, fineDim, fineSteps, &l.qkv, s.scratch)
	for t := range turn {
		// Queries and keys, all heads.
		row := qkv[t*width:][:2*fineDim]
		for h := 0; h < len(row); h += fineHeadDim {
			for i, by := range turn[t] {
				a, b := row[h+2*i], row[h+2*i+1]
				row[h+2*i], row[h+2*i+1] = float32(a*by[0])-float32(b*by[1]), float32(b*by[0])+float32(a*by[1])
			}
		}
	}
	gates := s.hidden[fineSteps*fineDim:][:fineSteps*fineHeads]
	l.gates.apply(gates, y, fineSteps, &s.workspace)
	for h := range fineHeads {
		at := h * fineHeadDim
		s.right.packTransposed(qkv[fineDim+at:], width, fineHeadDim, fineSteps)
		s.scratch = multiply(s.attention, fineSteps, qkv[at:], width, fineSteps, &s.right, s.scratch)
		for t := range fineSteps {
			softmax(s.attention[t*fineSteps:(t+1)*fineSteps], fineHeadDim)
		}
		s.right.pack(qkv[2*fineDim+at:], width, fineSteps, fineHeadDim)
		s.scratch = multiply(s.hidden[at:], fineDim, s.attention, fineSteps, fineSteps, &s.right, s.scratch)
		for t := range fineSteps {
			gate := float32(1 / (1 + math.Exp(-float64(gates[t*fineHeads+h]))))
			for i := range fineHeadDim {
				s.hidden[t*fineDim+at+i] *= gate
			}
		}
	}
	s.scratch = multiply(y, fineDim, s.hidden, fineDim, fineSteps, &l.project, s.scratch)
	addAll(x, y)
	rms(y, x, l.norm2)
	hidden := s.hidden[:fineSteps*fineHidden]
	l.expand.apply(hidden, y, fineSteps, &s.workspace)
	gelu(hidden)
	l.reduce.apply(y, hidden, fineSteps, &s.workspace)
	addAll(x, y)
}

func addAll(x, y []float32) { add(len(x)/kernelCols, &x[0], &y[0]) }
