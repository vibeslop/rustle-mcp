package h264

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// The fast loops must do what the plain ones do, extremes included.
func TestKernels(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	from, start := make([]byte, 64*32), make([]byte, 64*32)
	for round := range 3000 {
		for i := range from {
			from[i], start[i] = byte(r.Uint32()), byte(r.Uint32())
			if round%2 == 0 {
				from[i] = byte(255 * (r.Uint32() & 1))
			}
		}
		w, h := 4<<r.IntN(3), 4<<r.IntN(3)
		fx, fy := r.IntN(8), r.IntN(8)
		for _, k := range []struct {
			name       string
			fast, slow func(to []byte)
		}{
			{"average", func(to []byte) { average(to, 32, from, 32, w, h) }, func(to []byte) { averageGo(to, 32, from, 32, w, h) }},
			{"across", func(to []byte) { across(to, 32, from, 32, w, h) }, func(to []byte) { acrossGo(to, 32, from, 32, w, h, 255) }},
			{"down", func(to []byte) { down(to, 32, from, 32, w, h) }, func(to []byte) { downGo(to, 32, from, 32, w, h, 255) }},
			{"blend", func(to []byte) { blend(to, 32, from, 32, w, h, fx, fy) }, func(to []byte) { blendGo(to, 32, from, 32, w, h, fx, fy) }},
		} {
			a, b := bytes.Clone(start), bytes.Clone(start)
			k.fast(a)
			k.slow(b)
			if !bytes.Equal(a, b) {
				for i := range a {
					if a[i] != b[i] {
						t.Fatalf("%s %dx%d (%d, %d): sample %d, %d is %d, not %d", k.name, w, h, fx, fy, i%32, i/32, a[i], b[i])
					}
				}
			}
		}
	}
}
