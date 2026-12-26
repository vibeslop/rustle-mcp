package av1

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The written-out transforms give what the specification's steps give, for coefficients that
// need no clamping.
func TestLines(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for log := 2; log <= 6; log++ {
		for kind := range uint8(2) {
			if kind == sine && log > 4 {
				continue
			}
			for places := 4; places <= min(1<<log, 32); places *= 2 {
				for range 200 {
					a := make([]int32, 1<<log)
					for i := range places {
						a[i] = int32(r.IntN(2000) - 1000)
					}
					b := slices.Clone(a)
					along(log, kind, places)(a)
					carefully(b, log, kind, 30)
					if !slices.Equal(a, b) {
						t.Fatalf("size %d kind %d places %d: %v, want %v", 1<<log, kind, places, a, b)
					}
				}
			}
		}
	}
}
