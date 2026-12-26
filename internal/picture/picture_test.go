package picture

import (
	"fmt"
	"math"
	"math/rand"
	"os/exec"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// flat is a picture of one colour.
func flat(w, h int, y, u, v byte) *codec.Picture {
	p := &codec.Picture{Width: w, Height: h, StrideY: w, StrideC: (w + 1) / 2, Matrix: 1, Transfer: 1, Primaries: 1}
	p.Y, p.U, p.V = make([]byte, w*h), make([]byte, (w+1)/2*((h+1)/2)), make([]byte, (w+1)/2*((h+1)/2))
	for i := range p.Y {
		p.Y[i] = y
	}
	for i := range p.U {
		p.U[i], p.V[i] = u, v
	}
	return p
}

func TestFlatStaysFlat(t *testing.T) {
	for _, size := range [][2]int{{284, 160}, {33, 17}, {1920, 1080}, {2500, 1400}, {1, 1}} {
		p := flat(1279, 719, 16, 128, 128)
		p.Y = flat(1279, 719, 235, 0, 0).Y
		rgb := Render(p, View{Width: size[0], Height: size[1]})
		for i, v := range rgb {
			if v != 255 {
				t.Fatalf("%v: byte %d is %d, want 255", size, i, v)
			}
		}
	}
}

// TestTurn checks that a crop of a turned video is the turned crop.
func TestTurn(t *testing.T) {
	p := flat(64, 48, 0, 128, 128)
	p.Full = true
	for y := range 48 {
		for x := range 64 {
			p.Y[y*64+x] = byte(x*2 + y*2)
		}
	}
	for turn := range 4 {
		w, h := 64, 48
		if turn&1 == 1 {
			w, h = h, w
		}
		whole := Render(p, View{Turn: turn, Width: w, Height: h})
		crop := [4]float64{0.25, 0.5, 0.5, 0.25}
		part := Render(p, View{Turn: turn, Crop: &crop, Width: w / 2, Height: h / 4})
		for y := range h / 4 {
			for x := range w / 2 {
				a, b := whole[3*((y+h/2)*w+x+w/4)], part[3*(y*(w/2)+x)]
				if math.Abs(float64(a)-float64(b)) > 1 {
					t.Fatalf("turn %d: pixel %d,%d is %d, want %d", turn, x, y, b, a)
				}
			}
		}
	}
	upright := Render(p, View{Turn: 1, Width: 48, Height: 64})
	// Clockwise, the bottom left corner becomes the top left.
	if want := p.Y[47*64]; upright[0] != want {
		t.Errorf("corner %d, want %d", upright[0], want)
	}
}

// TestScale compares with ffmpeg's Lanczos scaler, whose sizes, cells and crops these are.
func TestScale(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg")
	}
	for _, c := range []struct{ w, h, W, H int }{{854, 480, 284, 160}, {1920, 1080, 284, 160}, {1920, 1080, 1568, 882}, {640, 360, 1280, 720}, {1280, 720, 1280, 720}, {720, 1280, 90, 160}} {
		t.Run(fmt.Sprintf("%dx%d to %dx%d", c.w, c.h, c.W, c.H), func(t *testing.T) {
			t.Parallel()
			source := fmt.Sprintf("testsrc2=size=%dx%d:rate=1:duration=1,format=yuv420p,setparams=colorspace=bt709:range=tv", c.w, c.h)
			raw, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", source, "-pix_fmt", "yuv420p", "-f", "rawvideo", "-").Output()
			if err != nil {
				t.Skip(err)
			}
			want, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", source, "-vf",
				fmt.Sprintf("scale=%d:%d:flags=lanczos+accurate_rnd+full_chroma_int+full_chroma_inp:in_chroma_loc=left,format=rgb24", c.W, c.H), "-f", "rawvideo", "-").Output()
			if err != nil {
				t.Skip(err)
			}
			n := c.w * c.h
			p := &codec.Picture{Width: c.w, Height: c.h, StrideY: c.w, StrideC: c.w / 2, Y: raw[:n], U: raw[n : n+n/4], V: raw[n+n/4:], Matrix: 1}
			got := Render(p, View{Width: c.W, Height: c.H})
			sum := 0.0
			for i := range got {
				d := float64(got[i]) - float64(want[i])
				sum += d * d
			}
			db := 10 * math.Log10(255*255/(sum/float64(len(got))+1e-9))
			t.Logf("%.1f dB", db)
			if db < 55 {
				t.Errorf("%.1f dB from ffmpeg's", db)
			}
		})
	}
}

func BenchmarkRender(b *testing.B) {
	for _, c := range []struct{ w, h, W, H int }{{854, 480, 284, 160}, {1920, 1080, 284, 160}, {1920, 1080, 1568, 882}} {
		b.Run(fmt.Sprintf("%d to %d", c.w, c.W), func(b *testing.B) {
			p := flat(c.w, c.h, 0, 128, 128)
			for i := range p.Y {
				p.Y[i] = byte(rand.Int())
			}
			for b.Loop() {
				Render(p, View{Width: c.W, Height: c.H})
			}
		})
	}
}
