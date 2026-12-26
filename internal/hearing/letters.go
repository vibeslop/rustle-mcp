package hearing

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"
	"sync/atomic"
)

// The Conformer predicts a shared phonetic alphabet every 40 ms. The caller
// gets an approximation of the sounds, including tone marks, in Latin script.
//
// Unpack half a layer at a time and reuse the buffer for the next layer so
// the full model never has to fit in memory at float32 precision.
const (
	lettersDim    = 256
	lettersHidden = 768
	lettersHeads  = 4
	lettersHead   = lettersDim / lettersHeads
	lettersDepth  = 12
	lettersMiddle = lettersDepth / 2
	lettersTaps   = 31
	lettersBands  = 80
	// The first layers look at 3 x 3 patches through 64 channels, halving time and bands twice.
	lettersFront = 64
	// lettersFrames is how many spectrogram rows make one step of the output.
	lettersFrames = 4
	stepSeconds   = lettersFrames * hop / float64(Rate)
	// quarterRun is how many inputs share a scale in the packed weights.
	quarterRun = 32
	// lettersBlock is how many moments go through a wide layer together, to stay in cache.
	lettersBlock = 32
)

// alphabet is what each output means; 0 is no letter. Marks follow the letter they are on.
var alphabet = []rune("\x00 'abcdefghijklmnopqrstuvwxyz\u0300\u0301\u0302\u0303\u0304\u0306\u0309\u030c\u031b\u0323")

//go:embed weights/letters.bin
var letterWeights []byte

// quarter is a layer whose weights are still packed.
type quarter struct {
	out, in int
	data    []byte
	bias    []float32
}

type letterLayer struct {
	before, attend, convolve, between, after, last norm

	widen1, narrow1, query, gather quarter
	gate, mix, widen2, narrow2     quarter
	// window is the depthwise convolution, in the order its kernel reads.
	window     []float32
	windowBias []float32
}

type letterNetwork struct {
	first, second         []float32 // 9 taps of lettersFront channels
	firstBias, secondBias []float32
	// third is the one matrix small enough to have been stored whole.
	third     packed
	thirdBias []float32
	into      quarter
	layers    [lettersDepth]letterLayer
	out, back quarter
}

// halves reads half-precision numbers.
func (r *tensors) halves(n int) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = half(binary.LittleEndian.Uint16(r.file[i*2:]))
	}
	r.file = r.file[n*2:]
	return v
}

func half(b uint16) float32 {
	sign, exponent, fraction := float32(1), int(b>>10&31), float32(b&1023)
	if b>>15 != 0 {
		sign = -1
	}
	if exponent == 0 {
		return sign * fraction / (1 << 24)
	}
	return sign * float32(math.Ldexp(float64(1024+fraction), exponent-25))
}

func (r *tensors) quarter(out, in int) quarter {
	runs := (in + quarterRun - 1) / quarterRun
	size := lanes(out) * runs * kernelCols * (2 + quarterRun/2)
	q := quarter{out: out, in: in, data: r.file[:size]}
	r.file = r.file[size:]
	q.bias = r.halves(out)
	return q
}

// signed is every weight a half byte can hold.
var signed = [16]float32{-8, -7, -6, -5, -4, -3, -2, -1, 0, 1, 2, 3, 4, 5, 6, 7}

// unpack writes the weights the way multiply reads them.
func (q *quarter) unpack(p *packed) {
	p.reset(q.in, q.out)
	from, to := q.data, p.data
	var scale [kernelCols]float32
	for range lanes(q.out) {
		for first := 0; first < q.in; first += quarterRun {
			for i := range scale {
				scale[i] = half(binary.LittleEndian.Uint16(from[i*2:]))
			}
			from = from[kernelCols*2:]
			for i := range quarterRun {
				if first+i < q.in {
					row, bytes := to[:kernelCols:kernelCols], from[i*kernelCols/2:][:kernelCols/2]
					for j, b := range bytes {
						row[2*j] = signed[b&15] * scale[2*j]
						row[2*j+1] = signed[b>>4] * scale[2*j+1]
					}
					to = to[kernelCols:]
				}
			}
			from = from[quarterRun*kernelCols/2:]
		}
	}
}

func unpackLetters() *letterNetwork {
	r := &tensors{file: letterWeights}
	normal := func() norm { return norm{r.halves(lettersDim), r.halves(lettersDim)} }
	// tapsFirst turns weights stored channel by channel into one row of channels per tap.
	tapsFirst := func(channels, taps int) []float32 {
		from, to := r.halves(channels*taps), make([]float32, channels*taps)
		for c := range channels {
			for t := range taps {
				to[t*channels+c] = from[c*taps+t]
			}
		}
		return to
	}
	n := &letterNetwork{}
	n.first, n.firstBias = tapsFirst(lettersFront, 9), r.halves(lettersFront)
	n.second, n.secondBias = tapsFirst(lettersFront, 9), r.halves(lettersFront)
	third := r.halves(lettersFront * lettersFront)
	n.thirdBias = r.halves(lettersFront)
	n.into = r.quarter(lettersDim, lettersFront*lettersBands/4)
	for i := range n.layers {
		l := &n.layers[i]
		l.before, l.widen1, l.narrow1 = normal(), r.quarter(lettersHidden, lettersDim), r.quarter(lettersDim, lettersHidden)
		l.attend, l.query, l.gather = normal(), r.quarter(3*lettersDim, lettersDim), r.quarter(lettersDim, lettersDim)
		l.convolve, l.gate = normal(), r.quarter(2*lettersDim, lettersDim)
		window := r.halves(lettersDim * lettersTaps)
		l.window, l.windowBias = make([]float32, len(window)), r.halves(lettersDim)
		for c := range lettersDim {
			for t := range lettersTaps {
				l.window[(c/kernelCols*lettersTaps+t)*kernelCols+c%kernelCols] = window[c*lettersTaps+t]
			}
		}
		l.between, l.mix = normal(), r.quarter(lettersDim, lettersDim)
		l.after, l.widen2, l.narrow2 = normal(), r.quarter(lettersHidden, lettersDim), r.quarter(lettersDim, lettersHidden)
		l.last = normal()
	}
	n.out, n.back = r.quarter(len(alphabet), lettersDim), r.quarter(lettersDim, len(alphabet))
	n.third.packTransposed(third, lettersFront, lettersFront, lettersFront)
	return n
}

// letterSpace is one worker's memory.
type letterSpace struct {
	wide, scratch []float32
	qkv, scores   []float32
	keys, values  packed
	line          []float32
}

func room(v []float32, n int) []float32 {
	if cap(v) < n {
		return make([]float32, n)
	}
	return v[:n]
}

// letterPiece is a stretch of audio on its way through the network.
type letterPiece struct {
	steps int
	x     []float32
	mel   []float32 // what it was made from
}

// product is one matrix unpacked for the moment, with its bias.
type product struct {
	weights packed
	bias    []float32
}

func (p *product) apply(dst, x []float32, rows int, s *letterSpace) {
	n := p.weights.n
	s.scratch = multiply(dst, n, x, p.weights.k, rows, &p.weights, s.scratch)
	for r := range rows {
		row := dst[r*n : r*n+n]
		for i, b := range p.bias {
			row[i] += b
		}
	}
}

// letterRun is pieces of audio on their way through the network.
type letterRun struct {
	*letterNetwork
	pieces []letterPiece
	spaces []letterSpace // one for each worker
	hands  [4]product
	turn   [][2]float32
}

// parallel does count pieces of work, each worker with its own space.
func (r *letterRun) parallel(count int, work func(i int, s *letterSpace)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := range min(len(r.spaces), count) {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < count; i = int(next.Add(1)) - 1 {
				work(i, &r.spaces[w])
			}
		})
	}
	wg.Wait()
}

func (r *letterRun) unpack(layers ...*quarter) {
	r.parallel(len(layers), func(i int, _ *letterSpace) {
		layers[i].unpack(&r.hands[i].weights)
		r.hands[i].bias = layers[i].bias
	})
}

// listen begins with pieces of audio: their spectrograms, looked at up close, with the last
// row held for `after` more.
func (n *letterNetwork) listen(audio [][]float32, after, workers int) *letterRun {
	r := &letterRun{letterNetwork: n, pieces: make([]letterPiece, len(audio)), spaces: make([]letterSpace, max(1, workers))}
	r.unpack(&n.into)
	r.parallel(len(audio), func(i int, s *letterSpace) { r.pieces[i] = n.front(letterMel(audio[i], after), &r.hands[0], s) })
	longest := 0
	for _, p := range r.pieces {
		longest = max(longest, p.steps)
	}
	r.turn = make([][2]float32, longest*lettersHead/2)
	for t := range longest {
		for i := range lettersHead / 2 {
			sin, cos := math.Sincos(float64(t) * math.Pow(10000, -float64(i)/(lettersHead/2)))
			r.turn[t*lettersHead/2+i] = [2]float32{float32(cos), float32(sin)}
		}
	}
	return r
}

// layer takes the pieces through one layer.
func (r *letterRun) layer(i int) {
	l, hands := &r.layers[i], &r.hands
	r.unpack(&l.widen1, &l.narrow1, &l.query, &l.gather)
	r.parallel(len(r.pieces), func(p int, s *letterSpace) {
		feed(&r.pieces[p], &l.before, &hands[0], &hands[1], s)
		attend(&r.pieces[p], &l.attend, &hands[2], &hands[3], r.turn, s)
	})
	r.unpack(&l.gate, &l.mix, &l.widen2, &l.narrow2)
	r.parallel(len(r.pieces), func(p int, s *letterSpace) {
		l.convolution(&r.pieces[p], &hands[0], &hands[1], s)
		feed(&r.pieces[p], &l.after, &hands[2], &hands[3], s)
		for t := range r.pieces[p].steps {
			row := r.pieces[p].x[t*lettersDim:][:lettersDim]
			l.last.level(row, row)
		}
	})
}

// scores returns the letters' logits at every step of each piece of audio and of what is held
// after it.
func (n *letterNetwork) scores(audio [][]float32, after, workers int) [][]float32 {
	r := n.listen(audio, after, workers)
	var out, back product
	n.out.unpack(&out.weights)
	n.back.unpack(&back.weights)
	out.bias, back.bias = n.out.bias, n.back.bias
	for i := range n.layers {
		r.layer(i)
		if i == lettersMiddle {
			r.parallel(len(r.pieces), func(p int, s *letterSpace) { guess(&r.pieces[p], &out, &back, s) })
		}
	}
	scores := make([][]float32, len(r.pieces))
	r.parallel(len(r.pieces), func(p int, s *letterSpace) {
		scores[p] = make([]float32, r.pieces[p].steps*len(alphabet))
		out.apply(scores[p], r.pieces[p].x, r.pieces[p].steps, s)
	})
	return scores
}

// front looks at the spectrogram through two rounds of 3 x 3 windows, two apart. It keeps
// only the rows of the first round that the second still needs.
func (n *letterNetwork) front(mel []float32, into *product, s *letterSpace) letterPiece {
	const across1, across2 = lettersBands / 2, lettersBands / 4
	const wide1, wide2 = across1 * lettersFront, across2 * lettersFront
	rows := len(mel) / lettersBands
	middle := (rows + 1) / 2
	p := letterPiece{steps: (middle + 1) / 2, mel: mel}
	p.x = make([]float32, p.steps*lettersDim)
	var ring [3][]float32
	for i := range ring {
		ring[i] = make([]float32, wide1)
	}
	first := func(r int) {
		row := ring[r%3]
		for b := range across1 {
			to := row[b*lettersFront:][:lettersFront]
			copy(to, n.firstBias)
			for t := range 9 {
				i, j := 2*r+t/3-1, 2*b+t%3-1
				if i < 0 || i >= rows || j < 0 || j >= lettersBands {
					continue
				}
				v, w := mel[i*lettersBands+j], n.first[t*lettersFront:][:lettersFront]
				for c := range to {
					to[c] += w[c] * v
				}
			}
		}
		silu(row)
	}
	mix := product{weights: n.third, bias: n.thirdBias}
	s.wide, s.line = room(s.wide, lettersBlock*wide2), room(s.line, lettersBlock*wide2)
	made := 0
	for start := 0; start < p.steps; start += lettersBlock {
		count := min(lettersBlock, p.steps-start)
		for k := range count {
			r := start + k
			for ; made < min(middle, 2*r+2); made++ {
				first(made)
			}
			for b := range across2 {
				to := s.wide[k*wide2+b*lettersFront:][:lettersFront]
				copy(to, n.secondBias)
				for t := range 9 {
					i, j := 2*r+t/3-1, 2*b+t%3-1
					if i < 0 || i >= middle || j < 0 || j >= across1 {
						continue
					}
					from, w := ring[i%3][j*lettersFront:][:lettersFront], n.second[t*lettersFront:][:lettersFront]
					for c := range to {
						to[c] += w[c] * from[c]
					}
				}
			}
		}
		mix.apply(s.line, s.wide, count*across2, s)
		silu(s.line[:count*wide2])
		// The next layer was trained on each channel's bands together.
		for t := range count {
			for b := range across2 {
				for c, v := range s.line[t*wide2+b*lettersFront:][:lettersFront] {
					s.wide[t*wide2+c*across2+b] = v
				}
			}
		}
		into.apply(p.x[start*lettersDim:], s.wide, count, s)
	}
	return p
}

// feed adds half of what two layers with a bend between them make of each moment.
func feed(p *letterPiece, before *norm, widen, narrow *product, s *letterSpace) {
	s.line, s.wide = room(s.line, lettersBlock*lettersDim), room(s.wide, lettersBlock*lettersHidden)
	for first := 0; first < p.steps; first += lettersBlock {
		rows := min(lettersBlock, p.steps-first)
		x := p.x[first*lettersDim:][:rows*lettersDim]
		for r := range rows {
			before.level(s.line[r*lettersDim:][:lettersDim], x[r*lettersDim:][:lettersDim])
		}
		widen.apply(s.wide, s.line, rows, s)
		silu(s.wide[:rows*lettersHidden])
		narrow.apply(s.line, s.wide, rows, s)
		for i := range x {
			x[i] += s.line[i] / 2
		}
	}
}

// attend lets every moment take from every other what its question asks for.
func attend(p *letterPiece, before *norm, query, gather *product, turn [][2]float32, s *letterSpace) {
	const wide = 3 * lettersDim
	steps := p.steps
	s.qkv, s.line = room(s.qkv, steps*wide), room(s.line, lettersBlock*lettersDim)
	s.scores = room(s.scores, lettersBlock*max(padded(steps), lettersDim))
	for first := 0; first < steps; first += lettersBlock {
		rows := min(lettersBlock, steps-first)
		for r := range rows {
			before.level(s.line[r*lettersDim:][:lettersDim], p.x[(first+r)*lettersDim:][:lettersDim])
		}
		query.apply(s.qkv[first*wide:], s.line, rows, s)
	}
	// Questions and keys turn with time, so that their product knows how far apart they are.
	for t := range steps {
		angles := turn[t*lettersHead/2:][:lettersHead/2]
		for part := range 2 * lettersHeads {
			v := s.qkv[t*wide+part*lettersHead:][:lettersHead]
			low, high := v[:lettersHead/2], v[lettersHead/2:]
			for i, a := range angles {
				x, y := low[i], high[i]
				low[i], high[i] = float32(x*a[0])-float32(y*a[1]), float32(y*a[0])+float32(x*a[1])
			}
		}
	}
	s.wide = room(s.wide, steps*lettersDim)
	for h := range lettersHeads {
		s.keys.packTransposed(s.qkv[lettersDim+h*lettersHead:], wide, lettersHead, steps)
		s.values.pack(s.qkv[2*lettersDim+h*lettersHead:], wide, steps, lettersHead)
		for first := 0; first < steps; first += lettersBlock {
			rows := min(lettersBlock, steps-first)
			s.scratch = multiply(s.scores, steps, s.qkv[first*wide+h*lettersHead:], wide, rows, &s.keys, s.scratch)
			for r := range rows {
				softmax(s.scores[r*steps:][:steps], lettersHead)
			}
			s.scratch = multiply(s.wide[first*lettersDim+h*lettersHead:], lettersDim, s.scores, steps, rows, &s.values, s.scratch)
		}
	}
	for first := 0; first < steps; first += lettersBlock {
		rows := min(lettersBlock, steps-first)
		gather.apply(s.line, s.wide[first*lettersDim:], rows, s)
		for i, v := range s.line[:rows*lettersDim] {
			p.x[first*lettersDim+i] += v
		}
	}
}

// convolution mixes each channel with itself over 1.24 s.
func (l *letterLayer) convolution(p *letterPiece, gate, mix *product, s *letterSpace) {
	const edge = lettersTaps / 2 * lettersDim
	s.line, s.scores = room(s.line, lettersBlock*lettersDim), room(s.scores, lettersBlock*2*lettersDim)
	s.wide = room(s.wide, 2*edge+p.steps*lettersDim)
	gated := s.wide
	clear(gated[:edge])
	clear(gated[edge+p.steps*lettersDim:])
	for first := 0; first < p.steps; first += lettersBlock {
		rows := min(lettersBlock, p.steps-first)
		for r := range rows {
			l.convolve.level(s.line[r*lettersDim:][:lettersDim], p.x[(first+r)*lettersDim:][:lettersDim])
		}
		gate.apply(s.scores, s.line, rows, s)
		for r := range rows {
			from := s.scores[r*2*lettersDim:][:2*lettersDim]
			to := gated[edge+(first+r)*lettersDim:][:lettersDim]
			for i := range to {
				to[i] = from[i] / (1 + quickExp(-from[lettersDim+i]))
			}
		}
	}
	for first := 0; first < p.steps; first += lettersBlock {
		rows := min(lettersBlock, p.steps-first)
		for r := range rows {
			row := s.scores[r*lettersDim:][:lettersDim]
			depthwise(lettersDim/kernelCols, lettersTaps, &tapOffsets[0], &gated[(first+r)*lettersDim], &l.window[0], &row[0])
			for i, b := range l.windowBias {
				row[i] += b
			}
			l.between.level(row, row)
		}
		silu(s.scores[:rows*lettersDim])
		mix.apply(s.line, s.scores, rows, s)
		for i, v := range s.line[:rows*lettersDim] {
			p.x[first*lettersDim+i] += v
		}
	}
}

// tapOffsets is where the depthwise kernel finds each tap's moment.
var tapOffsets = func() (at [lettersTaps]int) {
	for t := range at {
		at[t] = t * lettersDim
	}
	return at
}()

// guess scores the letters halfway through and tells the layers after what it found.
func guess(p *letterPiece, out, back *product, s *letterSpace) {
	n := len(alphabet)
	s.line, s.scores = room(s.line, lettersBlock*lettersDim), room(s.scores, lettersBlock*n)
	for first := 0; first < p.steps; first += lettersBlock {
		rows := min(lettersBlock, p.steps-first)
		x := p.x[first*lettersDim:][:rows*lettersDim]
		out.apply(s.scores, x, rows, s)
		for r := range rows {
			softmax(s.scores[r*n:][:n], 1)
		}
		back.apply(s.line, s.scores, rows, s)
		for i := range x {
			x[i] += s.line[i]
		}
	}
}

// level gives a moment's channels a mean of 0 and a variance of 1, then its own scale.
func (n *norm) level(dst, x []float32) {
	sum := float32(0)
	for _, v := range x {
		sum += v
	}
	mean, square := sum/float32(len(x)), float32(0)
	for _, v := range x {
		square += (v - mean) * (v - mean)
	}
	scale := float32(1 / math.Sqrt(float64(square)/float64(len(x))+1e-5))
	weight, bias := n.weight[:len(x)], n.bias[:len(x)]
	dst = dst[:len(x)]
	for i, v := range x {
		dst[i] = (v-mean)*scale*weight[i] + bias[i]
	}
}

// quickExp is e^x to a few parts in ten thousand, which is closer than the weights are.
func quickExp(x float32) float32 {
	x = min(max(x, -80), 80) * 1.44269504
	whole := float32(math.Floor(float64(x)))
	f := x - whole
	power := 1 + f*(0.69583356+f*(0.22606716+f*0.078024523))
	return power * math.Float32frombits(uint32(int32(whole)+127)<<23)
}

func silu(x []float32) {
	for i, v := range x {
		x[i] = v / (1 + quickExp(-v))
	}
}
