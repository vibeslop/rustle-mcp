// Package picture turns decoded frames into the RGB images a model is shown: cut out, scaled
// with a Lanczos filter, turned upright and converted from the video's colours.
package picture

import (
	"math"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// View is what to show of a frame.
type View struct {
	// Crop is [x, y, width, height] as fractions of the upright frame; nil for all of it.
	Crop *[4]float64
	// Turn is the quarter turns clockwise that put the frame upright.
	Turn int
	// Width and Height are the size of the image to make.
	Width, Height int
}

// Render makes an RGB image, three bytes a pixel, row by row.
func Render(p *codec.Picture, v View) []byte {
	if p.Interlaced {
		p = still(p)
	}
	region := [4]float64{0, 0, 1, 1}
	if v.Crop != nil {
		region = *v.Crop
	}
	width, height := v.Width, v.Height
	x, y, w, h := region[0], region[1], region[2], region[3]
	switch v.Turn & 3 { // Where the region lies in the frame as it is stored.
	case 1:
		x, y, w, h = y, 1-x-w, h, w
	case 2:
		x, y = 1-x-w, 1-y-h
	case 3:
		x, y, w, h = 1-y-h, x, h, w
	}
	if v.Turn&1 == 1 {
		width, height = height, width
	}
	W, H := float64(p.Width), float64(p.Height)
	x, y, w, h = x*W, y*H, max(1, w*W), max(1, h*H)
	luma := plane{p.Y, p.StrideY, p.Width, p.Height}
	u := plane{p.U, p.StrideC, (p.Width + 1) / 2, (p.Height + 1) / 2}
	c := u
	c.data = p.V
	// Chroma samples sit level with the left one of each two luma samples, and halfway
	// between two rows.
	area := [4]float64{x, y, w, h}
	chroma := [4]float64{(x-0.5)/2 + 0.5, y / 2, w / 2, h / 2}
	if p.Centred {
		chroma[0] = x / 2
	}
	if p.Whole {
		u.width, u.height, chroma = p.Width, p.Height, area
		c.width, c.height = p.Width, p.Height
	}
	var planes [3][]int32
	var wait sync.WaitGroup
	if p.Width*p.Height > 1<<20 {
		wait.Go(func() { planes[1] = scale(u, chroma, width, height) })
		wait.Go(func() { planes[2] = scale(c, chroma, width, height) })
		planes[0] = scale(luma, area, width, height)
		wait.Wait()
	} else {
		planes = [3][]int32{scale(luma, area, width, height), scale(u, chroma, width, height), scale(c, chroma, width, height)}
	}
	if p.Matrix == 0 { // Green, blue and red, as some screen recorders keep them.
		planes[0], planes[1], planes[2] = planes[2], planes[0], planes[1]
	}
	rgb := convert(planes, colours(p))
	for _, s := range planes {
		give(s)
	}
	if hdr := brightness(p); hdr != nil {
		hdr(rgb)
	}
	return Turn(rgb, width, height, v.Turn)
}

type plane struct {
	data          []byte
	stride        int
	width, height int
}

// halve averages each two by two samples: a cheap first step of a large reduction. Eight
// samples are added at a time, as 16-bit numbers in one 64-bit word.
func (p plane) halve() plane {
	out := plane{width: p.width / 2, height: p.height / 2}
	out.stride = out.width
	if s, ok := spareHalves.Get().(*[]byte); ok && cap(*s) >= out.width*out.height {
		out.data = (*s)[:out.width*out.height]
	} else {
		out.data = make([]byte, out.width*out.height)
	}
	const low = 0x00ff00ff00ff00ff
	for y := range out.height {
		a, b := p.data[2*y*p.stride:][:2*out.width], p.data[(2*y+1)*p.stride:][:2*out.width]
		row := out.data[y*out.stride:][:out.width]
		x := 0
		for ; x+4 <= len(row); x += 4 {
			s, t := word(a[2*x:]), word(b[2*x:])
			sum := (s&low + s>>8&low + t&low + t>>8&low + 0x0002000200020002) >> 2 & low
			sum = (sum | sum>>8) & 0x0000ffff0000ffff
			sum |= sum >> 16
			r := row[x : x+4 : x+4]
			r[0], r[1], r[2], r[3] = byte(sum), byte(sum>>8), byte(sum>>16), byte(sum>>24)
		}
		for ; x < len(row); x++ {
			row[x] = byte((int(a[2*x]) + int(a[2*x+1]) + int(b[2*x]) + int(b[2*x+1]) + 2) / 4)
		}
	}
	return out
}

func word(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 | uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// Numbers here are integers with this many bits below the point.
const (
	weightBits = 14 // a filter's weights
	sampleBits = 6  // samples between the two passes, and what convert takes
)

// filter is, for each output sample, the first input sample it is made of and the weights
// of that and the following ones.
type filter struct {
	first   []int32
	weights []int32
	taps    int
}

type filterKey struct {
	from, length float64
	size, count  int
}

var filters = struct {
	sync.Mutex
	known map[filterKey]*filter
}{known: map[filterKey]*filter{}}

// filterFor scales the input samples from `from` over length to size output samples; the
// input has count samples, and the outermost stand in for the ones past them. What lies
// around a crop is taken into account, so that a crop is exactly that part of the whole.
func filterFor(from, length float64, size, count int) *filter {
	key := filterKey{from, length, size, count}
	filters.Lock()
	defer filters.Unlock()
	if f := filters.known[key]; f != nil {
		return f
	}
	if len(filters.known) > 64 {
		clear(filters.known)
	}
	step := length / float64(size)
	stretch := max(1, step)
	taps := min(int(math.Ceil(6*stretch))+1, count)
	f := &filter{first: make([]int32, size), weights: make([]int32, size*taps), taps: taps}
	w := make([]float64, taps)
	for i := range size {
		centre := from + float64((float64(i)+0.5)*step)
		start := int(math.Ceil(centre - 3*stretch - 0.5))
		stop := int(math.Floor(centre + 3*stretch - 0.5))
		first := min(max(0, start), count-taps)
		clear(w)
		sum := 0.0
		for k := start; k <= stop; k++ {
			v := lanczos((float64(k) + 0.5 - centre) / stretch)
			w[min(max(k-first, 0), taps-1)] += v
			sum += v
		}
		// Rounded so that the weights add up to one exactly: a flat area stays as it was.
		left, largest := int32(1<<weightBits), 0
		out := f.weights[i*taps:][:taps]
		for k, v := range w {
			out[k] = int32(math.Round(v / sum * (1 << weightBits)))
			left -= out[k]
			if out[k] > out[largest] {
				largest = k
			}
		}
		out[largest] += left
		f.first[i] = int32(first)
	}
	filters.known[key] = f
	return f
}

func lanczos(x float64) float64 {
	if x == 0 {
		return 1
	}
	if x <= -3 || x >= 3 {
		return 0
	}
	x *= math.Pi
	return 3 * math.Sin(x) * math.Sin(x/3) / (x * x)
}

var spare, spareHalves sync.Pool

func take(n int) []int32 {
	if s, ok := spare.Get().(*[]int32); ok && cap(*s) >= n {
		return (*s)[:n]
	}
	return make([]int32, n)
}

func give(s []int32) { spare.Put(&s) }

func giveHalf(s []byte) { spareHalves.Put(&s) }

// scale resamples region [x, y, w, h] of a plane.
func scale(p plane, region [4]float64, width, height int) []int32 {
	// Averaging halves what the filter has to read. It leaves twice the pixels asked for at
	// least, where it is too fine to see.
	halved := false
	defer func() {
		if halved {
			giveHalf(p.data)
		}
	}()
	for region[2] >= 5*float64(width) && region[3] >= 5*float64(height) && p.width >= 16 && p.height >= 16 {
		half := p.halve()
		if halved {
			giveHalf(p.data)
		}
		p, halved = half, true
		for i := range region {
			region[i] /= 2
		}
	}
	across := filterFor(region[0], region[2], width, p.width)
	down := filterFor(region[1], region[3], height, p.height)
	low, high := int(across.first[0]), 0
	for _, f := range across.first {
		low, high = min(low, int(f)), max(high, int(f)+across.taps)
	}
	out := take(width * height)
	row := take(high - low)
	for y := range height {
		// Rows first: they are added four at a time into one row...
		weights := down.weights[y*down.taps:][:down.taps]
		at := int(down.first[y])*p.stride + low
		clear(row)
		k := 0
		for ; k+4 <= len(weights); k += 4 {
			add4(row, p.data[at:], p.stride, weights[k:k+4:k+4])
			at += 4 * p.stride
		}
		for ; k < len(weights); k++ {
			in, w := p.data[at:][:len(row)], weights[k]
			for x := range row {
				row[x] += int32(in[x]) * w
			}
			at += p.stride
		}
		// ...which then is filtered along its length.
		line := out[y*width:][:width]
		taps := across.taps
		for x := range line {
			in := row[int(across.first[x])-low:][:taps]
			w := across.weights[x*taps:][:taps]
			sum := int32(0)
			for i, v := range in {
				sum += (v >> (weightBits - sampleBits)) * w[i]
			}
			line[x] = sum >> weightBits
		}
	}
	give(row)
	return out
}

func add4(row []int32, in []byte, stride int, w []int32) {
	n := len(row)
	a, b, c, d := in[:n], in[stride:][:n], in[2*stride:][:n], in[3*stride:][:n]
	w0, w1, w2, w3 := w[0], w[1], w[2], w[3]
	for x := range row {
		row[x] += int32(a[x])*w0 + int32(b[x])*w1 + int32(c[x])*w2 + int32(d[x])*w3
	}
}

// matrix is what makes RGB of luma and chroma, in 1/65536.
type matrix struct {
	black, y, rv, gu, gv, bu int32
	// plain is samples that are red, green and blue already.
	plain bool
}

// colours reads the stream's own description. A video that has none is taken as players
// take it: HD's colours at HD's sizes, television's before that below.
func colours(p *codec.Picture) matrix {
	kr, kb := 0.299, 0.114
	switch p.Matrix {
	case 1:
		kr, kb = 0.2126, 0.0722
	case 4, 5, 6, 7:
	case 9, 10:
		kr, kb = 0.2627, 0.0593
	default:
		if min(p.Width, p.Height) >= 720 {
			kr, kb = 0.2126, 0.0722
		}
	}
	y, c, black := 255.0/219, 255.0/224, int32(16)
	if p.Full {
		y, c, black = 1, 1, 0
	}
	kg := 1 - kr - kb
	fixed := func(v float64) int32 { return int32(math.Round(v * 65536)) }
	if p.Matrix == 0 {
		return matrix{black: black << sampleBits, y: fixed(y), plain: true}
	}
	return matrix{black: black << sampleBits, y: fixed(y), rv: fixed(c * 2 * (1 - kr)), bu: fixed(c * 2 * (1 - kb)),
		gu: fixed(c * 2 * (1 - kb) * kb / kg), gv: fixed(c * 2 * (1 - kr) * kr / kg)}
}

func convert(planes [3][]int32, m matrix) []byte {
	Y, U, V := planes[0], planes[1][:len(planes[0])], planes[2][:len(planes[0])]
	out := make([]byte, 3*len(Y))
	const shift = 16 + sampleBits
	const half = 1 << (shift - 1)
	at := out
	if m.plain {
		for i := range Y {
			for k, s := range [3]int32{Y[i], U[i], V[i]} {
				at[k] = byte(min(max((int64(s-m.black)*int64(m.y)+half)>>shift, 0), 255))
			}
			at = at[3:]
		}
		return out
	}
	for i, y := range Y {
		u, v := int64(U[i]-128<<sampleBits), int64(V[i]-128<<sampleBits)
		l := int64(y-m.black)*int64(m.y) + half
		r, g, b := (l+v*int64(m.rv))>>shift, (l-u*int64(m.gu)-v*int64(m.gv))>>shift, (l+u*int64(m.bu))>>shift
		if uint64(r|g|b) > 255 {
			r, g, b = min(max(r, 0), 255), min(max(g, 0), 255), min(max(b, 0), 255)
		}
		at[2], at[1], at[0] = byte(b), byte(g), byte(r)
		at = at[3:]
	}
	return out
}

// Turn turns an RGB image of width by height clockwise by quarter turns.
func Turn(rgb []byte, width, height, turns int) []byte {
	if turns &= 3; turns == 0 {
		return rgb
	}
	out := make([]byte, len(rgb))
	for y := range height {
		for x := range width {
			var to int
			switch turns {
			case 1:
				to = x*height + height - 1 - y
			case 2:
				to = (height-1-y)*width + width - 1 - x
			case 3:
				to = (width-1-x)*height + y
			}
			copy(out[3*to:3*to+3], rgb[3*(y*width+x):])
		}
	}
	return out
}

// brightness makes a high dynamic range picture one for a normal screen, which is what a
// model's picture is taken for; without it such videos look grey. nil for other videos.
func brightness(p *codec.Picture) func(rgb []byte) {
	const pq, hlg = 16, 18
	wide := p.Primaries == 9
	if p.Transfer != pq && p.Transfer != hlg {
		return nil
	}
	// linear is each code's light, 1 being the white of a sheet of paper.
	var linear [256]float32
	for i := range linear {
		v := float64(i) / 255
		if p.Transfer == pq {
			// SMPTE ST 2084, up to 10,000 cd/m2, of which 203 are paper white.
			e := math.Pow(v, 1/78.84375)
			linear[i] = float32(math.Pow(max(0, e-0.8359375)/(18.8515625-18.6875*e), 1/0.1593017578125) * 10000 / 203)
		} else {
			// ARIB STD-B67 on a screen of 1,000 cd/m2.
			e := v * v / 3
			if v > 0.5 {
				e = (math.Exp((v-0.55991073)/0.17883277) + 0.28466892) / 12
			}
			linear[i] = float32(math.Pow(e, 1.2) * 1000 / 203)
		}
	}
	return func(rgb []byte) {
		const peak = 1000.0 / 203
		for i := 0; i+2 < len(rgb); i += 3 {
			r, g, b := linear[rgb[i]], linear[rgb[i+1]], linear[rgb[i+2]]
			if wide { // From BT.2020's primaries to BT.709's.
				r, g, b = 1.6605*r-0.5876*g-0.0728*b, -0.1246*r+1.1329*g-0.0083*b, -0.0182*r-0.1006*g+1.1187*b
			}
			// Highlights are rolled off by the brightest of the three, which keeps the hue.
			if m := max(r, g, b); m > 0 {
				k := (1 + m/(peak*peak)) / (1 + 0.35*m) * 1.1
				r, g, b = r*k, g*k, b*k
			}
			rgb[i], rgb[i+1], rgb[i+2] = shade(r), shade(g), shade(b)
		}
	}
}

// shades is the sRGB code of light in 1/4096.
var shades = sync.OnceValue(func() *[4097]byte {
	t := new([4097]byte)
	for i := range t {
		v := float64(i) / 4096
		if v <= 0.0031308 {
			v *= 12.92
		} else {
			v = 1.055*math.Pow(v, 1/2.4) - 0.055
		}
		t[i] = byte(math.Round(v * 255))
	}
	return t
})

func shade(v float32) byte { return shades()[int(min(max(v, 0), 1)*4096)] }
