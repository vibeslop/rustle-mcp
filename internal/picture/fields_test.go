package picture

import (
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// A square that moved between the fields has clean edges again, and what stood still keeps
// all its rows.
func TestInterlacedFramesBecomeOneMoment(t *testing.T) {
	const w, h = 128, 96
	p := &codec.Picture{Width: w, Height: h, StrideY: w, StrideC: w / 2, Interlaced: true,
		Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4)}
	for y := range h {
		for x := range w {
			v := byte(60)
			if left := 20 + y&1*12; x >= left && x < left+30 && y >= 20 && y < 70 {
				v = 200
			}
			if x >= 100 && y%12 == 5 { // Thin lines that don't move.
				v = 220
			}
			p.Y[y*w+x] = v
		}
	}
	out := still(p)
	for y := 24; y < 66; y++ {
		for x := range 90 {
			want := byte(60)
			if x >= 20 && x < 50 {
				want = 200
			}
			if got := out.Y[y*w+x]; got != want {
				t.Fatalf("(%d, %d) is %d, want %d", x, y, got, want)
			}
		}
	}
	for y := range h {
		for x := 104; x < w; x++ {
			if out.Y[y*w+x] != p.Y[y*w+x] {
				t.Fatalf("a still line changed at (%d, %d)", x, y)
			}
		}
	}
}
