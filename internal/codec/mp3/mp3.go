package mp3

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
)

// lines is the frequencies a granule holds for each channel.
const lines = 576

type decoder struct {
	rate, channels int
	last           int
	// reservoir is the ends of earlier frames, which later ones may start in.
	reservoir []byte
	main      []byte
	state     [2]channel
	granules  [4]granule
	positions [2][40]uint8
	out       [2][2 * lines]float32
	views     [][]float32
}

type channel struct {
	freq    [lines]float32
	overlap [lines / 2]float32
	history [(15 + 18 + 1) * 64]float32
}

// granule is the side information of half a frame of one channel.
type granule struct {
	bands                   []uint8
	length, pairs, compress int
	gain, kind              int
	mixed                   bool
	long, short             int
	tables                  [3]int
	regions                 [3]int
	blockGain               [3]int
	boost, coarse, second   bool
	shared                  int
}

// New makes a decoder. The frames say everything themselves.
func New([]byte) (codec.Audio, error) { return &decoder{}, nil }

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }

func (d *decoder) Reset() {
	d.reservoir = d.reservoir[:0]
	d.state = [2]channel{}
	d.positions = [2][40]uint8{}
}

// bitReader reads from the top bit down; past the end it reads zeros.
type bitReader struct {
	data []byte
	at   int
}

func (r *bitReader) peek() uint32 {
	i := r.at >> 3
	if i+8 <= len(r.data) {
		return uint32(binary.BigEndian.Uint64(r.data[i:]) << (r.at & 7) >> 32)
	}
	v := uint64(0)
	for k := range 8 {
		v <<= 8
		if i+k < len(r.data) {
			v |= uint64(r.data[i+k])
		}
	}
	return uint32(v << (r.at & 7) >> 32)
}

func (r *bitReader) u(n int) int {
	if n == 0 {
		return 0
	}
	v := r.peek() >> (32 - n)
	r.at += n
	return int(v)
}

func (r *bitReader) flag() bool { return r.u(1) != 0 }

var errFrame = fmt.Errorf("an MP3 frame: %w", codec.ErrDamaged)

func (d *decoder) Decode(packet []byte) ([][]float32, error) {
	size, samples, rate, channels := container.MPEGFrame(packet)
	if size == 0 || len(packet) < 5 {
		return d.silence(d.last), errFrame
	}
	if channels != d.channels || rate != d.rate {
		d.Reset()
		d.channels, d.rate = channels, rate
		d.views = make([][]float32, channels)
	}
	d.last = samples
	header := [4]byte(packet)
	r := &bitReader{data: packet[:min(size, len(packet))], at: 32}
	if header[1]&1 == 0 {
		r.at += 16
	}
	if layer := 4 - int(packet[1]>>1&3); layer != 3 {
		if err := d.early(r, header, layer); err != nil {
			return d.silence(samples), err
		}
		for c := range d.views {
			d.views[c] = d.out[c][:samples]
		}
		return d.views, nil
	}
	halves := samples / lines
	begin, ok := d.side(r, header, halves)
	if !ok || r.at > len(r.data)*8 {
		d.Reset()
		return d.silence(samples), errFrame
	}
	// The frame's data begins up to 511 bytes back, at the end of the frames before.
	body := r.data[r.at/8:]
	have := min(begin, len(d.reservoir))
	d.main = append(append(d.main[:0], d.reservoir[len(d.reservoir)-have:]...), body...)
	main := &bitReader{data: d.main}
	var err error
	if have < begin {
		// Its beginning went by before decoding started.
		d.silence(samples)
		err = errFrame
	} else {
		for h := range halves {
			d.half(main, header, h)
		}
	}
	rest := d.main[min(len(d.main), (main.at+7)/8):]
	if err != nil {
		rest = d.main
	}
	d.reservoir = append(d.reservoir[:0], rest[max(0, len(rest)-511):]...)
	for c := range d.views {
		d.views[c] = d.out[c][:samples]
	}
	return d.views, err
}

func (d *decoder) silence(samples int) [][]float32 {
	for c := range d.views {
		clear(d.out[c][:samples])
		d.views[c] = d.out[c][:samples]
	}
	return d.views
}

// rateRow is the row of the band tables for a header.
func rateRow(h [4]byte) int {
	row := int(h[2]>>2&3) + int(h[1]>>3&1+h[1]>>4&1)*3
	if row != 0 {
		row--
	}
	return row
}

// side reads what describes both halves of the frame, and how far back its data begins.
func (d *decoder) side(r *bitReader, h [4]byte, halves int) (begin int, ok bool) {
	full, row := h[1]&8 != 0, rateRow(h)
	shared := 0
	if full {
		begin = r.u(9)
		if d.channels == 1 {
			r.u(5)
		} else {
			r.u(3)
		}
		shared = r.u(4 * d.channels)
		if d.channels == 1 {
			shared <<= 4
		}
	} else {
		begin = r.u(8)
		r.u(d.channels)
	}
	total := 0
	for i := range halves * d.channels {
		g := &d.granules[i]
		*g = granule{length: r.u(12), pairs: r.u(9), gain: r.u(8)}
		total += g.length
		if g.pairs > 288 {
			return 0, false
		}
		if full {
			g.compress = r.u(4)
		} else {
			g.compress = r.u(9)
		}
		g.bands, g.long = longBands[row], 22
		if r.flag() {
			g.kind = r.u(2)
			if g.kind == 0 {
				return 0, false
			}
			g.mixed = r.flag()
			g.regions = [3]int{7, 255, 255}
			if g.kind == 2 {
				if g.mixed {
					g.bands, g.long, g.short = mixedBands[row], 6, 30
					if full {
						g.long = 8
					}
				} else {
					g.regions[0] = 8
					g.bands, g.long, g.short = shortBands[row], 0, 39
				}
			}
			g.tables[0], g.tables[1] = r.u(5), r.u(5)
			for k := range g.blockGain {
				g.blockGain[k] = r.u(3)
			}
		} else {
			for k := range g.tables {
				g.tables[k] = r.u(5)
			}
			g.regions = [3]int{r.u(4), r.u(3), 255}
		}
		g.boost = g.compress >= 500
		if full {
			g.boost = r.flag()
		}
		g.coarse, g.second = r.flag(), r.flag()
		// Which scale factors the second half takes over from the first.
		if full && i >= d.channels && g.kind != 2 {
			g.shared = shared >> (4 * (1 - (i - d.channels))) & 15
		}
	}
	return begin, total+r.at <= len(r.data)*8+begin*8
}

// half decodes 576 samples of each channel.
func (d *decoder) half(r *bitReader, h [4]byte, number int) {
	granules := d.granules[number*d.channels:][:d.channels]
	for c := range granules {
		g := &granules[c]
		end := r.at + g.length
		var factors [40]float32
		d.factors(r, h, g, c, &factors)
		clear(d.state[c].freq[:])
		g.values(r, end, &factors, &d.state[c].freq)
		r.at = end
	}
	if d.channels == 2 {
		left, right := &d.state[0].freq, &d.state[1].freq
		if h[3]>>6 == 1 {
			if h[3]&0x10 != 0 {
				d.intensity(h, &granules[0], granules[1].compress&1)
			} else if h[3]&0x20 != 0 {
				middle(left[:], right[:])
			}
		}
	}
	for c := range granules {
		g, s := &granules[c], &d.state[c]
		long := 0
		if g.mixed {
			long = 2
			if int(h[2]>>2&3)+int(h[1]>>3&1+h[1]>>4&1)*3 == 2 { // 8 kHz
				long = 4
			}
		}
		smooth := 31
		if g.short > 0 {
			smooth = long - 1
			reorder(s.freq[long*18:], g.bands[g.long:])
		}
		alias(s.freq[:], smooth)
		s.inverse(g.kind, long)
		// Every other sample of every other band is mirrored.
		for b := 18; b < lines; b += 36 {
			for i := 1; i < 18; i += 2 {
				s.freq[b+i] = -s.freq[b+i]
			}
		}
		s.synthesize(d.out[c][number*lines:][:lines])
	}
}

// quarter is 2^(-n/4) times y.
func quarter(y float32, n int) float32 { return y * float32(math.Exp2(-float64(n)/4)) }

var (
	partitions = [3][28]uint8{
		{6, 5, 5, 5, 6, 5, 5, 5, 6, 5, 7, 3, 11, 10, 0, 0, 7, 7, 7, 0, 6, 6, 6, 3, 8, 8, 5, 0},
		{8, 9, 6, 12, 6, 9, 9, 9, 6, 9, 12, 6, 15, 18, 0, 0, 6, 15, 12, 0, 6, 12, 9, 6, 6, 18, 9, 0},
		{9, 9, 6, 12, 9, 9, 9, 9, 9, 9, 12, 6, 18, 18, 0, 0, 12, 12, 12, 0, 12, 9, 9, 6, 15, 12, 9, 0},
	}
	factorBits = [16]uint8{0, 1, 2, 3, 12, 5, 6, 7, 9, 10, 11, 13, 14, 15, 18, 19}
	factorMods = [24]uint8{5, 5, 4, 4, 5, 5, 4, 1, 4, 3, 1, 1, 5, 6, 6, 1, 4, 4, 4, 1, 4, 3, 1, 1}
	boosts     = [10]uint8{1, 1, 1, 1, 2, 2, 3, 3, 3, 2}
)

// factors reads how much each band is amplified.
func (d *decoder) factors(r *bitReader, h [4]byte, g *granule, c int, out *[40]float32) {
	row := 0
	if g.short > 0 {
		row++
	}
	if g.long == 0 {
		row++
	}
	parts := partitions[row][:]
	var sizes [4]int
	shared, low := g.shared, false
	if h[1]&8 != 0 {
		part := int(factorBits[g.compress])
		sizes = [4]int{part >> 2, part >> 2, part & 3, part & 3}
	} else {
		low = true
		right := 0
		if h[3]&0x10 != 0 && c == 1 {
			right = 1
		}
		left := g.compress >> right
		k := right * 12
		for left >= 0 {
			product := 1
			for i := 3; i >= 0; i-- {
				mod := int(factorMods[k+i])
				sizes[i] = left / product % mod
				product *= mod
			}
			left -= product
			k += 4
			if k >= len(factorMods) {
				break
			}
		}
		parts = parts[min(k, len(parts)-4):]
	}
	var raw [44]uint8
	at := 0
	positions := &d.positions[c]
	for i := 0; i < 4 && parts[i] > 0; i++ {
		for range parts[i] {
			switch {
			case shared&8 != 0:
				raw[at] = positions[at]
			case sizes[i] == 0:
				raw[at], positions[at] = 0, 0
			default:
				v := uint8(r.u(sizes[i]))
				raw[at], positions[at] = v, v
				if low && int(v) == 1<<sizes[i]-1 {
					positions[at] = 255
				}
			}
			at++
		}
		shared <<= 1
	}
	raw[at], raw[at+1], raw[at+2] = 0, 0, 0
	shift := 1
	if g.coarse {
		shift = 2
	}
	if g.short > 0 {
		for i := 0; i < g.short; i++ {
			raw[g.long+i] += uint8(g.blockGain[i%3] << (3 - shift))
		}
	} else if g.boost {
		for i, v := range boosts {
			raw[11+i] += v
		}
	}
	exponent := 210 - g.gain
	if h[3]&0xe0 == 0x60 { // Middle and side are each larger by the square root of two.
		exponent += 2
	}
	gain := quarter(1.0/65536, exponent) // The synthesis window is twice as large.
	for i := range g.long + g.short {
		out[i] = quarter(gain, int(raw[i])<<shift)
	}
}

// powers is n^(4/3).
var powers = func() (t [8207]float32) {
	for i := range t {
		t[i] = float32(math.Pow(float64(i), 4.0/3))
	}
	return t
}()

// values reads the frequencies: pairs of values, then fours of ones, then nothing.
func (g *granule) values(r *bitReader, end int, factors *[40]float32, out *[lines]float32) {
	at, band, inBand, used := 0, 0, 0, 0
	factor := factors[0]
	left := g.pairs
	for region := 0; region < 3 && left > 0; region++ {
		table := g.tables[region]
		tree, more := codes[codeAt[table]:], int(extra[table])
		for count := g.regions[region]; count >= 0 && left > 0 && band < len(g.bands); count-- {
			width := int(g.bands[band])
			factor = factors[band]
			band++
			for range min(left, width/2) {
				if r.at > end {
					return
				}
				look := r.peek()
				bits, n := 0, 5
				leaf := int(tree[look>>27])
				for leaf < 0 {
					bits += n
					n = leaf & 7
					leaf = int(tree[int(look<<bits>>(32-n))-leaf>>3])
				}
				r.at += bits + leaf>>8
				for range 2 {
					v := leaf & 15
					leaf >>= 4
					if v != 0 {
						if v == 15 && more > 0 {
							v += r.u(more)
						}
						x := powers[v] * factor
						if r.u(1) != 0 {
							x = -x
						}
						out[at] = x
					}
					at++
				}
			}
			left -= width / 2
			inBand, used = width/2, 0
			if left < 0 {
				used = inBand + left
			}
		}
	}
	// Fours: the band changes on pairs.
	room := 0
	if left < 0 && inBand > 0 {
		room = inBand - used
	}
	next := func() bool {
		if room == 0 {
			if band >= len(g.bands) {
				return false
			}
			room, factor = int(g.bands[band])/2, factors[band]
			band++
		}
		room--
		return true
	}
	table := fours[:]
	if g.second {
		table = fours2[:]
	}
	for at+4 <= lines {
		look := r.peek()
		leaf := int(table[look>>28])
		if leaf&8 == 0 {
			leaf = int(table[leaf>>3+int(look<<4>>(32-leaf&3))])
		}
		r.at += leaf & 7
		if r.at > end {
			return
		}
		for k := range 4 {
			if k&1 == 0 && !next() {
				return
			}
			if leaf&(128>>k) != 0 {
				x := factor
				if r.u(1) != 0 {
					x = -x
				}
				out[at+k] = x
			}
		}
		at += 4
	}
}

func middle(left, right []float32) {
	for i, a := range left {
		b := right[i]
		left[i], right[i] = a+b, a-b
	}
}

// pans are how MPEG-1 shares a band between the two sides.
var pans = [7]float32{0, 0.21132487, 0.36602540, 0.5, 0.63397460, 0.78867513, 1}

// intensity spreads one channel over both sides in the bands where the second holds only
// that: above the last band with any sound of its own.
func (d *decoder) intensity(h [4]byte, g *granule, half int) {
	left, right := d.state[0].freq[:], d.state[1].freq[:]
	positions := &d.positions[1]
	bands := g.bands
	top := [3]int{-1, -1, -1}
	at := 0
	for i, w := range bands {
		for _, v := range right[at : at+int(w)] {
			if v != 0 {
				top[i%3] = i
				break
			}
		}
		at += int(w)
	}
	if g.long > 0 {
		m := max(top[0], top[1], top[2])
		top = [3]int{m, m, m}
	}
	blocks := 1
	if g.short > 0 {
		blocks = 3
	}
	full, sides := h[1]&8 != 0, h[3]&0x20 != 0
	for i := range blocks {
		last := len(bands) - blocks + i
		before := last - blocks
		positions[last] = positions[before]
		if top[i] >= before {
			positions[last] = 0
			if full {
				positions[last] = 3
			}
		}
	}
	limit := 64
	if full {
		limit = 7
	}
	at = 0
	for i, w := range bands {
		l, r := left[at:at+int(w)], right[at:at+int(w)]
		at += int(w)
		p := int(positions[i])
		if i <= top[i%3] || p >= limit {
			if sides {
				middle(l, r)
			}
			continue
		}
		a, b := float32(1), float32(1)
		if full {
			a, b = pans[p], pans[6-p]
		} else {
			b = quarter(1, (p+1)>>1<<half)
			if p&1 != 0 {
				a, b = b, 1
			}
		}
		if sides {
			a, b = a*math.Sqrt2, b*math.Sqrt2
		}
		for k, v := range l {
			l[k], r[k] = v*a, v*b
		}
	}
}

// reorder puts the values of three short blocks side by side.
func reorder(x []float32, bands []uint8) {
	var out [lines]float32
	n, from := 0, 0
	for i := 0; i < len(bands); i += 3 {
		w := int(bands[i])
		if from+3*w > len(x) { // Only a header that no encoder writes asks for so many.
			break
		}
		for k := range w {
			out[n], out[n+1], out[n+2] = x[from+k], x[from+w+k], x[from+2*w+k]
			n += 3
		}
		from += 3 * w
	}
	copy(x[:n], out[:n])
}

var butterflies = [2][8]float32{
	{0.85749293, 0.88174200, 0.94962865, 0.98331459, 0.99551782, 0.99916056, 0.99989920, 0.99999316},
	{0.51449576, 0.47173197, 0.31337745, 0.18191320, 0.09457419, 0.04096558, 0.01419856, 0.00369997},
}

// alias undoes what neighbouring bands leaked into each other.
func alias(x []float32, bands int) {
	for b := range max(0, bands) {
		s := x[18*b:][:36]
		for i := range 8 {
			u, d := s[18+i], s[17-i]
			s[18+i] = u*butterflies[0][i] - d*butterflies[1][i]
			s[17-i] = u*butterflies[1][i] + d*butterflies[0][i]
		}
	}
}

var (
	twiddles = [18]float32{0.73727734, 0.79335334, 0.84339145, 0.88701083, 0.92387953, 0.95371695, 0.97629601, 0.99144486, 0.99904822,
		0.67559021, 0.60876143, 0.53729961, 0.46174861, 0.38268343, 0.30070580, 0.21643961, 0.13052619, 0.04361938}
	shapes = [2][18]float32{
		{0.99904822, 0.99144486, 0.97629601, 0.95371695, 0.92387953, 0.88701083, 0.84339145, 0.79335334, 0.73727734,
			0.04361938, 0.13052619, 0.21643961, 0.30070580, 0.38268343, 0.46174861, 0.53729961, 0.60876143, 0.67559021},
		{1, 1, 1, 1, 1, 1, 0.99144486, 0.92387953, 0.79335334, 0, 0, 0, 0, 0, 0, 0.13052619, 0.38268343, 0.60876143},
	}
	twiddles3 = [6]float32{0.79335334, 0.92387953, 0.99144486, 0.60876143, 0.38268343, 0.13052619}
)

// inverse turns each band's 18 frequencies into 18 samples, overlapping the last granule's.
func (s *channel) inverse(kind, long int) {
	for b := range 32 {
		x, over := (*[18]float32)(s.freq[18*b:]), (*[9]float32)(s.overlap[9*b:])
		switch {
		case b < long:
			inverse36(x, over, &shapes[0])
		case kind == 2:
			t := *x
			copy(x[:6], over[:6])
			inverse12(t[0:], x[6:12], over[6:])
			inverse12(t[1:], x[12:18], over[6:])
			inverse12(t[2:], over[:6], over[6:])
		case kind == 3:
			inverse36(x, over, &shapes[1])
		default:
			inverse36(x, over, &shapes[0])
		}
	}
}

func cosine9(y *[9]float32) {
	s0, s2, s4, s6, s8 := y[0], y[2], y[4], y[6], y[8]
	t0 := s0 + s6*0.5
	s0 -= s6
	t4, t2 := (s4+s2)*0.93969262, (s8+s2)*0.76604444
	s6 = (s4 - s8) * 0.17364818
	s4 += s8 - s2
	s2 = s0 - s4*0.5
	y[4] = s4 + s0
	s8 = t0 - t2 + s6
	s0 = t0 - t4 + t2
	s4 = t0 + t4 - s6
	s1, s3, s5, s7 := y[1], y[3]*0.86602540, y[5], y[7]
	t0, t4, t2 = (s5+s1)*0.98480775, (s5-s7)*0.34202014, (s1+s7)*0.64278761
	s1 = (s1 - s5 - s7) * 0.86602540
	s5 = t0 - s3 - t2
	s7 = t4 - s3 - t0
	s3 = t4 + s3 - t2
	y[0], y[1], y[2], y[3] = s4-s7, s2+s1, s0-s3, s8+s5
	y[5], y[6], y[7], y[8] = s8-s5, s0+s3, s2-s1, s4+s7
}

func inverse36(x *[18]float32, over *[9]float32, shape *[18]float32) {
	var co, si [9]float32
	co[0], si[0] = -x[0], x[17]
	for i := range 4 {
		si[8-2*i], co[1+2*i] = x[4*i+1]-x[4*i+2], x[4*i+1]+x[4*i+2]
		si[7-2*i], co[2+2*i] = x[4*i+4]-x[4*i+3], -(x[4*i+3] + x[4*i+4])
	}
	cosine9(&co)
	cosine9(&si)
	for i := 1; i < 9; i += 2 {
		si[i] = -si[i]
	}
	for i := range 9 {
		o, sum := over[i], co[i]*twiddles[9+i]+si[i]*twiddles[i]
		over[i] = co[i]*twiddles[i] - si[i]*twiddles[9+i]
		x[i] = o*shape[i] - sum*shape[9+i]
		x[17-i] = o*shape[9+i] + sum*shape[i]
	}
}

func inverse12(x, out, over []float32) {
	third := func(a, b, c float32) (v [3]float32) {
		m, n := b*0.86602540, a-c*0.5
		return [3]float32{n + m, a + c, n - m}
	}
	co, si := third(-x[0], x[6]+x[3], x[12]+x[9]), third(x[15], x[12]-x[9], x[6]-x[3])
	si[1] = -si[1]
	for i := range 3 {
		o, sum := over[i], co[i]*twiddles3[3+i]+si[i]*twiddles3[i]
		over[i] = co[i]*twiddles3[i] - si[i]*twiddles3[3+i]
		out[i] = o*twiddles3[2-i] - sum*twiddles3[5-i]
		out[5-i] = o*twiddles3[5-i] + sum*twiddles3[2-i]
	}
}

var secants = [24]float32{
	10.19000816, 0.50060302, 0.50241929, 3.40760851, 0.50547093, 0.52249861, 2.05778098, 0.51544732, 0.56694406, 1.48416460, 0.53104258, 0.64682180,
	1.16943991, 0.55310392, 0.78815460, 0.97256821, 0.58293498, 1.06067765, 0.83934963, 0.62250412, 1.72244716, 0.74453628, 0.67480832, 5.10114861,
}

// cosine32 is a DCT-II over the 32 bands, for one of a band's 18 samples.
func cosine32(y []float32) {
	var t [4][8]float32
	for i := range 8 {
		x0, x1, x2, x3 := y[i*18], y[(15-i)*18], y[(16+i)*18], y[(31-i)*18]
		t0, t1 := x0+x3, x1+x2
		t2, t3 := (x1-x2)*secants[3*i], (x0-x3)*secants[3*i+1]
		t[0][i], t[1][i] = t0+t1, (t0-t1)*secants[3*i+2]
		t[2][i], t[3][i] = t3+t2, (t3-t2)*secants[3*i+2]
	}
	for k := range t {
		x := &t[k]
		x0, x7 := x[0]+x[7], x[0]-x[7]
		x1, x6 := x[1]+x[6], x[1]-x[6]
		x2, x5 := x[2]+x[5], x[2]-x[5]
		x3, x4 := x[3]+x[4], x[3]-x[4]
		xt := x7
		x7, x6, x5 = x6, x5, x4
		x0, x4 = x0+x3, x0-x3
		x1, x3 = x1+x2, x1-x2
		x[0], x[4] = x0+x1, (x0-x1)*0.70710677
		x5 += x6
		x6 = (x6 + x7) * 0.70710677
		x7 += xt
		x3 = (x3 + x4) * 0.70710677
		x5 -= x7 * 0.198912367
		x7 += x5 * 0.382683432
		x5 -= x7 * 0.198912367
		x0, xt = xt-x6, xt+x6
		x[1], x[2], x[3] = (xt+x7)*0.50979561, (x4+x3)*0.54119611, (x0-x5)*0.60134488
		x[5], x[6], x[7] = (x0+x5)*0.89997619, (x4-x3)*1.30656302, (xt-x7)*2.56291556
	}
	for i := range 7 {
		o := y[4*18*i:]
		o[0], o[18] = t[0][i], t[2][i]+t[3][i]+t[3][i+1]
		o[36], o[54] = t[1][i]+t[1][i+1], t[2][i+1]+t[3][i]+t[3][i+1]
	}
	o := y[4*18*7:]
	o[0], o[18], o[36], o[54] = t[0][7], t[2][7]+t[3][7], t[1][7], t[3][7]
}

// synthesize joins the 32 bands into sound.
func (s *channel) synthesize(out []float32) {
	steps := len(out) / 32
	for k := range steps {
		cosine32(s.freq[k:])
	}
	for k := 0; k < steps; k += 2 {
		x, z := s.freq[k:], s.history[k*64:]
		synth(x, z, out[32*k:][:64])
	}
	copy(s.history[:15*64], s.history[steps*64:])
}

// synth makes 64 samples of two steps of every band. z holds the last fifteen steps, 64
// numbers each, of which it uses every other.
func synth(x, z, out []float32) {
	const lin = 15 * 64
	z[lin+60], z[lin+62] = x[18*16], x[0]
	z[lin+124], z[lin+126] = x[1+18*16], x[1]
	pair(out, z[60:])
	pair(out[32:], z[124:])
	w := window[:]
	for i := 14; i >= 0; i-- {
		z[lin+4*i], z[lin+4*i+2] = x[18*(31-i)], x[1+18*(31-i)]
		z[lin+4*(i+16)], z[lin+4*(i-16)+2] = x[1+18*(1+i)], x[18*(1+i)]
		var a, b [2]float32
		for k := range 8 {
			w0, w1 := w[2*k], w[2*k+1]
			v, y := z[lin+4*i-k*64:], z[lin+4*i-(15-k)*64:]
			b[0] += v[0]*w1 + y[0]*w0
			b[1] += v[2]*w1 + y[2]*w0
			if k&1 == 0 {
				a[0] += v[0]*w0 - y[0]*w1
				a[1] += v[2]*w0 - y[2]*w1
			} else {
				a[0] += y[0]*w1 - v[0]*w0
				a[1] += y[2]*w1 - v[2]*w0
			}
		}
		w = w[16:]
		out[15-i], out[17+i], out[47-i], out[49+i] = a[0], b[0], a[1], b[1]
	}
}

func pair(out, z []float32) {
	out[0] = (z[14*64]-z[0])*29 + (z[64]+z[13*64])*213 + (z[12*64]-z[2*64])*459 + (z[3*64]+z[11*64])*2037 +
		(z[10*64]-z[4*64])*5153 + (z[5*64]+z[9*64])*6574 + (z[8*64]-z[6*64])*37489 + z[7*64]*75038
	z = z[2:]
	out[16] = z[14*64]*104 + z[12*64]*1567 + z[10*64]*9727 + z[8*64]*64019 - z[6*64]*9975 - z[4*64]*45 + z[2*64]*146 - z[0]*5
}
