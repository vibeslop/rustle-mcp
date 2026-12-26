package hearing

import (
	_ "embed"
	"math"
	"sync"
)

// Soundmaster uses a CED transformer over 16-by-16 spectrogram patches.
// Each column (160 ms) has its own scores for labels and more specific names.
const (
	dim        = 256
	heads      = 4
	headDim    = dim / heads
	hiddenDim  = 4 * dim
	depth      = 12
	labelCount = 527
	nameInputs = 3 * dim
	nameHidden = 512
	nameCount  = 542
	answers    = labelCount + nameCount
	patch      = 16
	bands      = melBands / patch
	// maxPatches is the most columns of patches one pass takes: 10.08 s.
	maxPatches = 63
)

//go:embed weights/master.bin
var weightFile []byte

type norm struct{ weight, bias []float32 }

type block struct {
	norm1          norm
	qkv, proj      linear
	norm2          norm
	expand, reduce linear
}

type network struct {
	bandScale, bandShift     [melBands]float32
	embed                    linear
	timePosition, bandOffset []float32
	blocks                   [depth]block
	last, headNorm           norm
	head                     linear
	nameNorm                 norm
	mix, name                linear
}

// Load each network on first use and release it when the server goes idle.
var (
	fineNet    = kept[fineNetwork]{make: func() *fineNetwork { return unpackFine(fineFile) }}
	soundsNet  = kept[network]{make: func() *network { return unpack(weightFile) }}
	lettersNet = kept[letterNetwork]{make: unpackLetters}
)

func fineLoaded() *fineNetwork      { return fineNet.get() }
func loaded() *network              { return soundsNet.get() }
func lettersLoaded() *letterNetwork { return lettersNet.get() }

// Rest forgets the unpacked networks. Whoever is using one keeps it until they are done.
func Rest() {
	soundsNet.drop()
	fineNet.drop()
	lettersNet.drop()
}

// kept is a value made when it is first needed, or needed again after a drop.
type kept[T any] struct {
	make  func() *T
	mu    sync.Mutex
	value *T
}

func (k *kept[T]) get() *T {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.value == nil {
		k.value = k.make()
	}
	return k.value
}

func (k *kept[T]) drop() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.value = nil
}

// Tensor order matches scripts/hearing/pack_master.py.
func unpack(file []byte) *network {
	r := &tensors{file: file}
	normal := func() norm { return norm{r.vector(dim), r.vector(dim)} }
	n := &network{}
	weight, bias, mean, variance := r.vector(melBands), r.vector(melBands), r.vector(melBands), r.vector(melBands)
	for i := range melBands {
		n.bandScale[i] = weight[i] / float32(math.Sqrt(float64(variance[i])+1e-5))
		n.bandShift[i] = bias[i] - float32(mean[i]*n.bandScale[i])
	}
	n.embed = r.linear(dim, patch*patch)
	n.timePosition, n.bandOffset = r.vector(dim*maxPatches), r.vector(dim*bands)
	for i := range n.blocks {
		n.blocks[i] = block{normal(), r.linear(3*dim, dim), r.linear(dim, dim), normal(), r.linear(hiddenDim, dim), r.linear(dim, hiddenDim)}
	}
	n.last, n.headNorm = normal(), normal()
	n.head = r.linear(labelCount, dim)
	n.nameNorm = norm{r.vector(nameInputs), r.vector(nameInputs)}
	n.mix, n.name = r.linear(nameHidden, nameInputs), r.linear(nameCount, nameHidden)
	return n
}

// workspace is one pass's memory, reused between passes.
type workspace struct {
	x, y, qkv, hidden, attention, scratch []float32
	right                                 packed
	// The name classifier uses the mean token from layers 6, 9 and 12 of each column.
	heard []float32
}

func newWorkspace() *workspace {
	const tokens = maxPatches * bands
	return &workspace{
		x: make([]float32, tokens*dim), y: make([]float32, tokens*dim), qkv: make([]float32, tokens*3*dim),
		hidden: make([]float32, tokens*hiddenDim), attention: make([]float32, tokens*tokens),
		heard: make([]float32, maxPatches*nameInputs),
	}
}

func (n *norm) apply(dst, x []float32, rows int) {
	dim := len(n.weight)
	for r := range rows {
		in, out := x[r*dim:r*dim+dim], dst[r*dim:r*dim+dim]
		var sum float32
		for _, v := range in {
			sum += v
		}
		mean := sum / float32(dim)
		var square float32
		for _, v := range in {
			d := v - mean
			square += d * d
		}
		scale := float32(1 / math.Sqrt(float64(square)/float64(dim)+1e-6))
		weight, bias := n.weight[:len(in)], n.bias[:len(in)]
		out = out[:len(in)]
		for i, v := range in {
			out[i] = (v-mean)*scale*weight[i] + bias[i]
		}
	}
}

// scores runs the network over patches columns of a spectrogram (mel, melBands per frame) and
// returns, column by column, how sure it is of each of AudioSet's labels and of each name.
func (n *network) scores(mel []float32, patches int, w *workspace) []float32 {
	tokens := patches * bands
	// One token per patch: its 256 values in y's place, embedded into x.
	raw := w.hidden[:tokens*patch*patch]
	for t := range patches {
		for f := range bands {
			token := raw[(t*bands+f)*patch*patch:][:patch*patch]
			for i := range patch {
				band := f*patch + i
				scale, shift := n.bandScale[band], n.bandShift[band]
				for j := range patch {
					token[i*patch+j] = float32(mel[(t*patch+j)*melBands+band]*scale) + shift
				}
			}
		}
	}
	x, y := w.x[:tokens*dim], w.y[:tokens*dim]
	n.embed.apply(x, raw, tokens, w)
	for t := range patches {
		for f := range bands {
			token := x[(t*bands+f)*dim:][:dim]
			for c := range token {
				token[c] += n.timePosition[c*maxPatches+t] + n.bandOffset[c*bands+f]
			}
		}
	}
	for i := range n.blocks {
		b := &n.blocks[i]
		b.norm1.apply(y, x, tokens)
		b.qkv.apply(w.qkv, y, tokens, w)
		for h := range heads {
			at := h * headDim
			w.right.packTransposed(w.qkv[dim+at:], 3*dim, headDim, tokens)
			w.scratch = multiply(w.attention, tokens, w.qkv[at:], 3*dim, tokens, &w.right, w.scratch)
			for r := range tokens {
				softmax(w.attention[r*tokens:(r+1)*tokens], headDim)
			}
			w.right.pack(w.qkv[2*dim+at:], 3*dim, tokens, headDim)
			w.scratch = multiply(w.hidden[at:], dim, w.attention, tokens, tokens, &w.right, w.scratch)
		}
		b.proj.apply(y, w.hidden, tokens, w)
		for j, v := range y {
			x[j] += v
		}
		b.norm2.apply(y, x, tokens)
		b.expand.apply(w.hidden, y, tokens, w)
		gelu(w.hidden[:tokens*hiddenDim])
		b.reduce.apply(y, w.hidden, tokens, w)
		for j, v := range y {
			x[j] += v
		}
		if i == 5 || i == 8 {
			for t := range patches {
				average := w.heard[t*nameInputs+(i/3-1)*dim:][:dim]
				clear(average)
				for f := range bands {
					for c, v := range x[(t*bands+f)*dim:][:dim] {
						average[c] += v / bands
					}
				}
			}
		}
	}
	n.last.apply(y, x, tokens)
	last := w.x[:patches*dim]
	clear(last)
	for t := range patches {
		row := last[t*dim:][:dim]
		for f := range bands {
			for c, v := range y[(t*bands+f)*dim:][:dim] {
				row[c] += v / bands
			}
		}
		copy(w.heard[t*nameInputs+2*dim:][:dim], row)
	}
	out := make([]float32, patches*answers)
	labels, names := w.hidden[:patches*labelCount], w.attention[:patches*nameCount]
	n.headNorm.apply(y, last, patches)
	n.head.apply(labels, y, patches, w)
	heard, mixed := w.heard[:patches*nameInputs], w.y[:patches*nameHidden]
	n.nameNorm.apply(heard, heard, patches)
	n.mix.apply(mixed, heard, patches, w)
	gelu(mixed)
	n.name.apply(names, mixed, patches, w)
	for t := range patches {
		row := out[t*answers:][:answers]
		copy(row, labels[t*labelCount:][:labelCount])
		copy(row[labelCount:], names[t*nameCount:][:nameCount])
	}
	for i, v := range out {
		out[i] = float32(1 / (1 + math.Exp(-float64(v))))
	}
	return out
}

// softmax divides a row of attention scores by the square root of the head's size and
// normalises it.
func softmax(row []float32, size int) {
	by := float32(1 / math.Sqrt(float64(size)))
	peak := row[0]
	for _, v := range row {
		peak = max(peak, v)
	}
	var sum float32
	for i, v := range row {
		e := exp((v - peak) * by)
		row[i] = e
		sum += e
	}
	scale := 1 / sum
	for i := range row {
		row[i] *= scale
	}
}

// exp is e^x for x <= 0, to float32 precision: 2^k from the exponent bits, times a
// polynomial for the rest. math.Exp takes several times as long.
func exp(x float32) float32 {
	if x < -87 {
		return 0
	}
	t := x * (1 / math.Ln2)
	k := int32(t - 0.5)
	r := x - float32(k)*math.Ln2
	p := 1 + r*(1+r*(1.0/2+r*(1.0/6+r*(1.0/24+r*(1.0/120+r*(1.0/720))))))
	return math.Float32frombits(math.Float32bits(p) + uint32(k<<23))
}

// geluTable holds the normal distribution's cumulative function from -8 to 8; beyond that
// it is 0 or 1 in float32. Interpolating between its steps is off by 5e-7 at most.
const (
	geluReach = 8
	geluSteps = 256
)

var geluTable = sync.OnceValue(func() *[2*geluReach*geluSteps + 2]float32 {
	var t [2*geluReach*geluSteps + 2]float32
	for i := range t {
		t[i] = float32(0.5 * math.Erfc(-(float64(i)/geluSteps-geluReach)/math.Sqrt2))
	}
	return &t
})

func gelu(x []float32) {
	table := geluTable()
	for i, v := range x {
		at := (v + geluReach) * geluSteps
		if at <= 0 {
			x[i] = 0
			continue
		}
		if at >= 2*geluReach*geluSteps {
			continue
		}
		k := int(at)
		low := table[k]
		x[i] = v * (low + (at-float32(k))*(table[k+1]-low))
	}
}
