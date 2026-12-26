// Package mdct is the inverse transform that Opus and Vorbis turn frequencies into sound
// with, for block sizes made of twos, threes and fives.
package mdct

import "math"

// Transform is safe for concurrent use.
type Transform struct {
	n      int
	twist  []complex64
	stages []stage
}

type stage struct {
	radix   int
	twiddle []complex64
}

// New prepares a transform of n frequencies, a multiple of four.
func New(n int) *Transform {
	t := &Transform{n: n, twist: make([]complex64, n/2)}
	for i := range t.twist {
		s, c := math.Sincos(math.Pi * (float64(i) + 0.125) / float64(n))
		t.twist[i] = complex(float32(c), float32(s))
	}
	for left := n / 2; left > 1; {
		radix := 4
		switch {
		case left%4 == 0:
		case left%2 == 0:
			radix = 2
		case left%3 == 0:
			radix = 3
		default:
			radix = 5
		}
		s := stage{radix: radix}
		for p := range left / radix {
			for j := 1; j < radix; j++ {
				sin, cos := math.Sincos(2 * math.Pi * float64(p*j) / float64(left))
				s.twiddle = append(s.twiddle, complex(float32(cos), float32(sin)))
			}
		}
		t.stages = append(t.stages, s)
		left /= radix
	}
	return t
}

func times(a, b complex64) complex64 {
	return complex(real(a)*real(b)-imag(a)*imag(b), real(a)*imag(b)+imag(a)*real(b))
}

func turned(a complex64) complex64 { return complex(-imag(a), real(a)) }

// Inverse turns the n frequencies x[0], x[stride] and so on into the n samples in the middle
// of their block of 2n: the rest mirrors these. work holds n numbers.
func (t *Transform) Inverse(out, x []float32, stride int, work []complex64) {
	n, half := t.n, t.n/2
	a, b := work[:half], work[half:n]
	out = out[:n]
	for i, w := range t.twist {
		a[i] = -times(complex(x[(n-1-2*i)*stride], x[2*i*stride]), w)
	}
	for i, v := range t.fourier(a, b) {
		v = times(v, t.twist[i])
		out[2*i], out[n-1-2*i] = -real(v), imag(v)
	}
}

// Rise adds the start of a block to the end of the last one, across the whole of window;
// Fall writes a block's end for the next to rise over. block is what Inverse made.
func Rise(out, block, window []float32) {
	n := len(window)
	out = out[:n]
	half := block[:n/2]
	for i, v := range half {
		at := n/2 - 1 - i
		out[at] -= window[at] * v
		out[n/2+i] += window[n/2+i] * v
	}
}

func Fall(out, block, window []float32) {
	n := len(window)
	out = out[:n]
	for i, v := range block[len(block)-n/2:] {
		out[i] = window[n-1-i] * v
		out[n-1-i] = window[i] * v
	}
}

// fourier is an unscaled inverse FFT (Stockham's, which needs no reordering). It returns
// whichever of its two arguments the result ended up in.
func (t *Transform) fourier(x, y []complex64) []complex64 {
	s := 1
	m := len(x)
	for _, stage := range t.stages {
		m /= stage.radix
		w := stage.twiddle
		switch stage.radix {
		case 2:
			for p := range m {
				w1 := w[p]
				a, b := x[s*p:][:s], x[s*(p+m):][:s]
				c, d := y[2*s*p:][:s], y[2*s*p+s:][:s]
				for q := range a {
					u, v := a[q], b[q]
					c[q], d[q] = u+v, times(u-v, w1)
				}
			}
		case 3:
			const h = 0.8660254037844386
			for p := range m {
				w1, w2 := w[2*p], w[2*p+1]
				a, b, c := x[s*p:][:s], x[s*(p+m):][:s], x[s*(p+2*m):][:s]
				d, e, f := y[3*s*p:][:s], y[3*s*p+s:][:s], y[3*s*p+2*s:][:s]
				for q := range a {
					sum, dif := b[q]+c[q], b[q]-c[q]
					mid := complex(real(a[q])-real(sum)/2, imag(a[q])-imag(sum)/2)
					rot := complex(-h*imag(dif), h*real(dif))
					d[q], e[q], f[q] = a[q]+sum, times(mid+rot, w1), times(mid-rot, w2)
				}
			}
		case 4:
			for p := range m {
				w1, w2, w3 := w[3*p], w[3*p+1], w[3*p+2]
				a, b, c, d := x[s*p:][:s], x[s*(p+m):][:s], x[s*(p+2*m):][:s], x[s*(p+3*m):][:s]
				e, f, g, h := y[4*s*p:][:s], y[4*s*p+s:][:s], y[4*s*p+2*s:][:s], y[4*s*p+3*s:][:s]
				for q := range a {
					ac, sac := a[q]+c[q], a[q]-c[q]
					bd, sbd := b[q]+d[q], turned(b[q]-d[q])
					e[q], f[q], g[q], h[q] = ac+bd, times(sac+sbd, w1), times(ac-bd, w2), times(sac-sbd, w3)
				}
			}
		case 5:
			const c1, s1 = 0.30901699437494745, 0.9510565162951535
			const c2, s2 = -0.8090169943749475, 0.5877852522924731
			for p := range m {
				w1, w2, w3, w4 := w[4*p], w[4*p+1], w[4*p+2], w[4*p+3]
				for q := range s {
					a0, a1, a2, a3, a4 := x[s*p+q], x[s*(p+m)+q], x[s*(p+2*m)+q], x[s*(p+3*m)+q], x[s*(p+4*m)+q]
					p1, m1, p2, m2 := a1+a4, a1-a4, a2+a3, a2-a3
					u := complex(real(a0)+c1*real(p1)+c2*real(p2), imag(a0)+c1*imag(p1)+c2*imag(p2))
					v := complex(real(a0)+c2*real(p1)+c1*real(p2), imag(a0)+c2*imag(p1)+c1*imag(p2))
					ru := turned(complex(s1*real(m1)+s2*real(m2), s1*imag(m1)+s2*imag(m2)))
					rv := turned(complex(s2*real(m1)-s1*real(m2), s2*imag(m1)-s1*imag(m2)))
					o := y[5*s*p+q:]
					o[0] = a0 + p1 + p2
					o[s], o[2*s], o[3*s], o[4*s] = times(u+ru, w1), times(v+rv, w2), times(v-rv, w3), times(u-ru, w4)
				}
			}
		}
		x, y = y, x
		s *= stage.radix
	}
	return x
}
