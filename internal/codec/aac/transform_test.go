package aac

import (
	"math"
	"math/rand/v2"
	"testing"
)

func TestInverse(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, m := range twists() {
		in, out := make([]float32, m.size), make([]float32, 2*m.size)
		for i := range in {
			in[i] = r.Float32() - 0.5
		}
		m.inverse(out, in, make([]complex64, m.size/2), 1)
		n := float64(2 * m.size)
		for i := 0; i < len(out); i += 7 {
			want := 0.0
			for k, v := range in {
				want += float64(v) * math.Cos(2*math.Pi/n*(float64(i)+(n/2+1)/2)*(float64(k)+0.5))
			}
			if math.Abs(want-float64(out[i])) > 1e-3 {
				t.Fatalf("size %d, sample %d: %f, not %f", m.size, i, out[i], want)
			}
		}
	}
}
