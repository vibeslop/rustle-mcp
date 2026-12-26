package ac3

import (
	"fmt"
	"math"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

var errEnhancedCoupling = fmt.Errorf("Dolby Digital Plus with enhanced coupling: %w", codec.ErrUnsupported)

// scales are 2^-n, for the exponents.
var scales = func() (t [25]float32) {
	for i := range t {
		t[i] = float32(math.Ldexp(1, -i))
	}
	return t
}()

// groups are values that came with others in one number and wait for their turn, last first.
type groups struct {
	three, five [2]int
	threes      int
	fives       int
	eleven      int
	elevens     bool
}

// hiss is noise between -0.7 and 0.7, for what is too quiet to have been sent.
func (d *decoder) hiss() float32 {
	d.noise = d.noise*1664525 + 1013904223
	return float32(int32(d.noise)) * (0.7071 / (1 << 31))
}

// value reads the next number, coded this finely.
func (d *decoder) value(g *groups, kind uint8) float32 {
	r := &d.r
	switch kind {
	case 1:
		if g.threes == 0 {
			v := int(r.U(5))
			g.three, g.threes = [2]int{v % 3, v / 3 % 3}, 2
			return float32(v/9-1) * (2. / 3)
		}
		g.threes--
		return float32(g.three[g.threes]-1) * (2. / 3)
	case 2:
		if g.fives == 0 {
			v := int(r.U(7))
			g.five, g.fives = [2]int{v % 5, v / 5 % 5}, 2
			return float32(v/25-2) * (2. / 5)
		}
		g.fives--
		return float32(g.five[g.fives]-2) * (2. / 5)
	case 3:
		return float32(int(r.U(3))-3) * (2. / 7)
	case 4:
		if g.elevens {
			g.elevens = false
			return float32(g.eleven-5) * (2. / 11)
		}
		v := int(r.U(7))
		g.eleven, g.elevens = v%11, true
		return float32(v/11-5) * (2. / 11)
	case 5:
		return float32(int(r.U(4))-7) * (2. / 15)
	}
	n := int(kind) - 1
	if kind >= 14 {
		n = 14 + 2*int(kind-14)
	}
	return float32(int32(r.U(n)<<(32-n))) * (1. / (1 << 31))
}

// mantissas reads the frequencies themselves.
func (d *decoder) mantissas(b int) error {
	f := &d.frame
	var g groups
	var kinds [block]uint8
	var shared [block]float32
	var silent [block]bool
	done := false
	for c := range f.ch {
		if c == coupling || c >= f.n && c < low || c == low && !f.low {
			continue
		}
		ch := &f.ch[c]
		clear(ch.coef[:])
		if f.transform[c] {
			if b == 0 {
				if err := d.hybrid(c, 0, ch.end); err != nil {
					return err
				}
			}
			for i := range ch.end {
				ch.coef[i] = ch.ahead[b][i] * scales[ch.exps[i]]
			}
		} else {
			f.fineness(c, 0, ch.end, &quantisers, &kinds)
			for i, kind := range kinds[:ch.end] {
				switch {
				case kind != 0:
					ch.coef[i] = d.value(&g, kind) * scales[ch.exps[i]]
				case ch.dither && c != low:
					ch.coef[i] = d.hiss() * scales[ch.exps[i]]
				}
			}
		}
		if !ch.used || !f.coupled {
			continue
		}
		if !done {
			done = true
			from := &f.ch[coupling]
			if f.transform[coupling] {
				if b == 0 {
					if err := d.hybrid(coupling, f.from, f.to); err != nil {
						return err
					}
				}
				for i := f.from; i < f.to; i++ {
					shared[i] = from.ahead[b][i] * scales[from.exps[i]]
				}
			} else {
				f.fineness(coupling, f.from, f.to, &quantisers, &kinds)
				for i := f.from; i < f.to; i++ {
					if silent[i] = kinds[i] == 0; !silent[i] {
						shared[i] = d.value(&g, kinds[i]) * scales[from.exps[i]]
					}
				}
			}
		}
		band := -1
		for s := f.begin; 37+12*s < f.to; s++ {
			if s == f.begin || !f.joined[s] {
				band++
			}
			by := ch.coupling[band]
			if c == 1 && f.phases && f.turned[band] {
				by = -by
			}
			for i := 37 + 12*s; i < 49+12*s; i++ {
				if v := shared[i]; !silent[i] {
					ch.coef[i] = v * by
				} else if ch.dither { // Each channel has its own.
					ch.coef[i] = d.hiss() * scales[f.ch[coupling].exps[i]] * by
				}
			}
		}
	}
	return nil
}

// hybrid reads a channel's frequencies of all six blocks, which went through a second
// transform, along time (E.2.4).
func (d *decoder) hybrid(c, from, to int) error {
	f, r := &d.frame, &d.r
	ch := &f.ch[c]
	if ch.ahead == nil {
		ch.ahead = new([6][block]float32)
	}
	var kinds [block]uint8
	f.fineness(c, from, to, &fineQuantisers, &kinds)
	mode := int(r.U(2))
	most := uint8(16) // the finest with a gain
	if mode < 2 {
		most = 11
	}
	var gains [block + 3]uint8
	count := 0
	if mode > 0 {
		for _, kind := range kinds[from:to] {
			count += b2i(kind > 7 && kind <= most)
		}
		for i := 0; i < count; {
			if mode < 3 {
				gains[i] = uint8(int(r.U(1)) * mode)
				i++
				continue
			}
			v := uint8(r.U(5))
			if v > 26 {
				return errFrame
			}
			gains[i], gains[i+1], gains[i+2] = v/9, v/3%3, v%3
			i += 3
		}
	}
	next := 0
	for i := from; i < to; i++ {
		var x [6]float32
		switch kind := kinds[i]; {
		case kind == 0:
			for k := range x {
				x[k] = d.hiss()
			}
		case kind < 8:
			size := [8]int{0, 2, 3, 4, 5, 7, 8, 9}[kind]
			// The tables of the kinds before it come first.
			at := ([8]int{0, 0, 4, 12, 28, 60, 188, 444}[kind] + int(r.U(size))) * 12
			for k := range x {
				x[k] = float32(int16(uint16(vectors[at+2*k])|uint16(vectors[at+2*k+1])<<8)) / 32768
			}
		default:
			size := int(kind) - 5
			if kind > 17 {
				size = 14 + 2*int(kind-18)
			}
			gain := 0
			if mode > 0 && kind <= most {
				gain = int(gains[next])
				next++
			}
			short := size - gain
			for k := range x {
				v := int32(r.U(short)<<(32-short)) >> (32 - short)
				switch {
				case gain == 0: // Steps that lie evenly on both sides of zero.
					x[k] = float32(v) * 2 / float32(int(1)<<size-1)
				case v != -1<<(short-1):
					x[k] = float32(v) / float32(int(1)<<(size-1))
				default:
					// A large one, whose small values would have been coded otherwise.
					long := size - 2 + gain
					v = int32(r.U(long)<<(32-long)) >> (32 - long)
					least, step := float32(0.5), 1/float32(int(1)<<(size-1)-1)
					if gain == 2 {
						least, step = 0.25, 3/float32(int(1)<<(size+1)-2)
					}
					if v >= 0 {
						x[k] = least + float32(v)*step
					} else {
						x[k] = -least + float32(v+1)*step
					}
				}
			}
		}
		for m := range 6 {
			sum := x[0]
			for j := 1; j < 6; j++ {
				sum += float32(x[j] * cosines[m][j])
			}
			ch.ahead[m][i] = sum
		}
	}
	return nil
}

// cosines are the second transform's.
var cosines = func() (t [6][6]float32) {
	for m := range t {
		for j := range t[m] {
			t[m][j] = float32(math.Sqrt2 * math.Cos(float64(j*(2*m+1))*math.Pi/12))
		}
	}
	return t
}()

// extension reads how the highest frequencies are made from lower ones (E.2.6).
func (d *decoder) extension(b int) error {
	f, r := &d.frame, &d.r
	if b == 0 || r.Flag() {
		if f.extending = r.Flag(); !f.extending {
			for c := range f.n {
				f.ch[c].extended, f.ch[c].extensionSent = false, false
			}
			return nil
		}
		for c := range f.n {
			f.ch[c].extended = f.mode == 1 || r.Flag()
		}
		f.copyFrom = int(r.U(2))
		begin, end := int(r.U(3)), int(r.U(3))
		if f.extendFrom = begin + 2; begin >= 6 {
			f.extendFrom = begin*2 - 3
		}
		if f.extendTo = end + 5; end >= 3 {
			f.extendTo = end*2 + 3
		}
		if f.extendFrom >= f.extendTo || f.copyFrom >= f.extendFrom {
			return errFrame
		}
		if r.Flag() {
			for i := f.extendFrom + 1; i < f.extendTo; i++ {
				f.extendJoined[i] = r.Flag()
			}
		}
	}
	if !f.extending {
		return nil
	}
	for c := range f.n {
		ch := &f.ch[c]
		if !ch.extended {
			ch.extensionSent = false
			continue
		}
		if ch.extensionSent && !r.Flag() {
			continue
		}
		ch.extensionSent = true
		noise, master := float64(r.U(5))/32, int(r.U(2))
		at := 25 + 12*f.extendFrom
		for band, size := range f.extensionBands() {
			ch.extension[band] = 32 * coordinate(r, 2, master)
			part := (float64(at)+float64(size)/2)/float64(25+12*f.extendTo) - noise
			part = min(max(part, 0), 1)
			ch.blend[band] = [2]float32{float32(math.Sqrt(1 - part)), float32(math.Sqrt(part))}
			at += size
		}
	}
	return nil
}

// extensionBands are the sizes of the bands that are scaled as one.
func (f *frame) extensionBands() []int {
	sizes := []int{12}
	for i := f.extendFrom + 1; i < f.extendTo; i++ {
		if f.extendJoined[i] {
			sizes[len(sizes)-1] += 12
		} else {
			sizes = append(sizes, 12)
		}
	}
	return sizes
}

// extend makes the highest frequencies: copies of lower ones, with some noise.
func (d *decoder) extend(ch *channel) {
	f := &d.frame
	x := &ch.coef
	first, end := 25+12*f.copyFrom, 25+12*f.extendFrom
	from, to := first, end
	bands := f.extensionBands()
	var wrapped [18]bool
	for b, size := range bands {
		if from+size > end {
			from, wrapped[b] = first, true
		}
		for range size {
			if from == end {
				from = first
			}
			x[to] = x[from]
			to, from = to+1, from+1
		}
	}
	var power [18]float32
	at := end
	for b, size := range bands {
		sum := 0.0
		for _, v := range x[at : at+size] {
			sum += float64(v * v)
		}
		power[b] = float32(math.Sqrt(sum / float64(size)))
		at += size
	}
	if ch.notch > 0 { // Where two pieces meet.
		at := end
		for b, size := range bands {
			if b == 0 || wrapped[b] {
				for k, power := range [5]int{1, 2, 3, 2, 1} {
					x[at-2+k] *= float32(math.Exp2(-float64(ch.notch*power) / 15))
				}
			}
			at += size
		}
	}
	at = end
	for b, size := range bands {
		same, noise := ch.blend[b][0]*ch.extension[b], ch.blend[b][1]*ch.extension[b]*power[b]
		for i := at; i < at+size; i++ {
			// The noise is even between -1.73 and 1.73, whose power is one.
			x[i] = float32(x[i]*same) + float32(d.hiss()*2.4495*noise)
		}
		at += size
	}
}
