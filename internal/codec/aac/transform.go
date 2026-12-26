package aac

import (
	"math"
	"math/bits"
	"sync"
)

// transform is the inverse MDCT of size coefficients into 2*size samples, by way of a
// complex FFT of half as many points.
type transform struct {
	size          int
	before, after []complex64
	turns         []complex64
	order         []uint16
}

var (
	twists = sync.OnceValue(func() [2]transform { return [2]transform{newTransform(1024), newTransform(128)} })
	// The halves of the windows that rise: long and short, sine and Kaiser-Bessel.
	windows = sync.OnceValue(func() [2][2][]float32 {
		return [2][2][]float32{{sine(1024), sine(128)}, {bessel(1024, 4), bessel(128, 6)}}
	})
)

func sine(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(math.Sin(math.Pi / float64(2*n) * (float64(i) + 0.5)))
	}
	return w
}

func bessel(n int, alpha float64) []float32 {
	zero := func(x float64) float64 {
		sum, term := 1.0, 1.0
		for k := 1.0; term > sum*1e-18; k++ {
			term *= (x / (2 * k)) * (x / (2 * k))
			sum += term
		}
		return sum
	}
	sums := make([]float64, n+1)
	total := 0.0
	for i := range sums {
		r := 2*float64(i)/float64(n) - 1
		total += zero(math.Pi * alpha * math.Sqrt(max(0, 1-float64(r*r))))
		sums[i] = total
	}
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(math.Sqrt(sums[i] / total))
	}
	return w
}

func newTransform(size int) transform {
	n := size / 2
	t := transform{size: size, before: make([]complex64, n), after: make([]complex64, n), turns: make([]complex64, n/2), order: make([]uint16, n)}
	for i := range n {
		sin, cos := math.Sincos(-math.Pi / float64(size) * (float64(i) + 0.25))
		t.before[i] = complex(float32(cos), float32(sin))
		sin, cos = math.Sincos(-math.Pi / float64(size) * float64(i))
		t.after[i] = complex(float32(cos), float32(sin))
	}
	for i := range t.turns {
		sin, cos := math.Sincos(-2 * math.Pi * float64(i) / float64(n))
		t.turns[i] = complex(float32(cos), float32(sin))
	}
	shift := 16 - bits.Len(uint(n-1))
	for i := range t.order {
		t.order[i] = bits.Reverse16(uint16(i)) >> shift
	}
	return t
}

func times(a, b complex64) complex64 {
	return complex(float32(real(a)*real(b))-float32(imag(a)*imag(b)), float32(real(a)*imag(b))+float32(imag(a)*real(b)))
}

// inverse sets out, 2*size samples, to the transform of the coefficients. work holds
// size/2 numbers.
func (t *transform) inverse(out, in []float32, work []complex64, scale float32) {
	n := t.size / 2
	x := work[:n]
	in = in[:2*n]
	for i := range x {
		x[t.order[i]] = times(complex(in[2*i], in[2*n-1-2*i]), t.before[i])
	}
	// Two stages at a time where there are two.
	size := 1
	if bits.Len(uint(n))&1 == 0 {
		for i := 0; i < n; i += 2 {
			x[i], x[i+1] = x[i]+x[i+1], x[i]-x[i+1]
		}
		size = 2
	}
	for ; size < n; size *= 4 {
		step := n / (4 * size)
		for from := 0; from < n; from += 4 * size {
			a, b, c, d := x[from:][:size], x[from+size:][:size], x[from+2*size:][:size], x[from+3*size:][:size]
			for k := range a {
				p, q, r, s := a[k], b[k], c[k], d[k]
				if k > 0 {
					q, r = times(q, t.turns[2*k*step]), times(r, t.turns[k*step])
					at := 3 * k * step
					turn := t.turns[at%(n/2)]
					if at >= n/2 {
						turn = -turn
					}
					s = times(s, turn)
				}
				u, v := p+q, p-q
				w, y := r+s, r-s
				y = complex(imag(y), -real(y))
				a[k], b[k], c[k], d[k] = u+w, v+y, u-w, v-y
			}
		}
	}
	// Each number gives two values of a DCT-IV, one counted from either end, and each of
	// those is there twice in the output, mirrored.
	for i := range n {
		v := times(x[i], t.after[i])
		even, odd := real(v)*scale, -imag(v)*scale
		if at := 2 * i; at < n {
			out[3*n-1-at], out[3*n+at] = -even, -even
			out[n-1-at], out[n+at] = odd, -odd
		} else {
			out[at-n], out[3*n-1-at] = even, -even
			out[n+at], out[5*n-1-at] = -odd, -odd
		}
	}
}
