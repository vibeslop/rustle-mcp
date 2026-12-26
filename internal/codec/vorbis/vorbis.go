// Package vorbis decodes Vorbis I, the sound of older Ogg and WebM files, after its
// specification (xiph.org/vorbis/doc/Vorbis_I_spec.html).
package vorbis

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mdct"
)

type decoder struct {
	channels, rate int
	books          []book
	floors         []floor
	residues       []residue
	mappings       []mapping
	modes          []mode

	// size, transform and window are for short blocks and long ones.
	size      [2]int
	transform [2]*mdct.Transform
	window    [2][]float32

	last  int
	ready bool
	tail  [][]float32
	out   [][]float32
	curve [][]float32
	spec  [][]float32
	block []float32
	work  []complex64
	kinds []uint8
	steps [][65]int32
}

type mode struct {
	long    int
	mapping int
}

type mapping struct {
	pairs    [][2]int
	mux      []int
	floors   []int
	residues []int
}

func damaged(what string) error { return fmt.Errorf("Vorbis %s: %w", what, codec.ErrDamaged) }

// New reads the three headers the way Matroska keeps them: a count, the lengths of the first
// two, then all three.
func New(config []byte) (d codec.Audio, err error) {
	if len(config) < 3 || config[0] != 2 {
		return nil, damaged("headers")
	}
	at := 1
	var lengths [2]int
	for i := range lengths {
		for at < len(config) {
			b := int(config[at])
			at++
			lengths[i] += b
			if b < 255 {
				break
			}
		}
	}
	first, setup := at+lengths[0], at+lengths[0]+lengths[1]
	if setup > len(config) || first < at || setup < first {
		return nil, damaged("headers")
	}
	return open(config[at:first], config[setup:])
}

func open(first, setup []byte) (*decoder, error) {
	if len(first) < 30 || string(first[1:7]) != "vorbis" || len(setup) < 8 || string(setup[1:7]) != "vorbis" {
		return nil, damaged("headers")
	}
	d := &decoder{channels: int(first[11]), rate: int(binary.LittleEndian.Uint32(first[12:]))}
	short, long := int(first[28]&15), int(first[28]>>4)
	if d.channels == 0 || d.rate == 0 || short < 6 || long > 13 || short > long {
		return nil, damaged("header")
	}
	d.size = [2]int{1 << short, 1 << long}
	for i, n := range d.size {
		d.transform[i] = mdct.New(n / 2)
		w := make([]float32, n/2)
		for j := range w {
			s := math.Sin(math.Pi / float64(n) * (float64(j) + 0.5))
			w[j] = float32(math.Sin(math.Pi / 2 * s * s))
		}
		d.window[i] = w
	}
	if err := d.setup(&reader{data: setup[7:]}); err != nil {
		return nil, err
	}
	half := d.size[1] / 2
	planes := func() (p [][]float32) {
		all := make([]float32, d.channels*half)
		for i := range d.channels {
			p = append(p, all[i*half:(i+1)*half:(i+1)*half])
		}
		return p
	}
	d.tail, d.out, d.curve, d.spec = planes(), planes(), planes(), planes()
	d.block, d.work = make([]float32, half), make([]complex64, half)
	d.steps = make([][65]int32, d.channels)
	return d, nil
}

func (d *decoder) Rate() int     { return d.rate }
func (d *decoder) Channels() int { return d.channels }
func (d *decoder) Reset()        { d.ready = false }

// setup reads the third header, which holds every table the sound is coded with.
func (d *decoder) setup(r *reader) error {
	for range r.bits(8) + 1 {
		b, err := readBook(r)
		if err != nil {
			return err
		}
		d.books = append(d.books, b)
	}
	for range r.bits(6) + 1 {
		if r.bits(16) != 0 {
			return damaged("header")
		}
	}
	for range r.bits(6) + 1 {
		switch r.bits(16) {
		case 0:
			// Only encoders from before 2000 wrote these.
			return fmt.Errorf("Vorbis with type 0 floors: %w", codec.ErrUnsupported)
		case 1:
		default:
			return damaged("floor")
		}
		f, err := readFloor(r, len(d.books))
		if err != nil {
			return err
		}
		d.floors = append(d.floors, f)
	}
	for range r.bits(6) + 1 {
		kind := r.bits(16)
		if kind > 2 {
			return damaged("residue")
		}
		s, err := d.readResidue(r, kind)
		if err != nil {
			return err
		}
		d.residues = append(d.residues, s)
	}
	for range r.bits(6) + 1 {
		if r.bits(16) != 0 {
			return damaged("mapping")
		}
		m := mapping{mux: make([]int, d.channels)}
		parts := 1
		if r.bits(1) == 1 {
			parts = r.bits(4) + 1
		}
		if r.bits(1) == 1 {
			wide := bits.Len(uint(d.channels - 1))
			for range r.bits(8) + 1 {
				p := [2]int{r.bits(wide), r.bits(wide)}
				if p[0] == p[1] || max(p[0], p[1]) >= d.channels {
					return damaged("mapping")
				}
				m.pairs = append(m.pairs, p)
			}
		}
		if r.bits(2) != 0 {
			return damaged("mapping")
		}
		if parts > 1 {
			for i := range m.mux {
				if m.mux[i] = r.bits(4); m.mux[i] >= parts {
					return damaged("mapping")
				}
			}
		}
		for range parts {
			r.bits(8)
			f, s := r.bits(8), r.bits(8)
			if f >= len(d.floors) || s >= len(d.residues) {
				return damaged("mapping")
			}
			m.floors, m.residues = append(m.floors, f), append(m.residues, s)
		}
		d.mappings = append(d.mappings, m)
	}
	for range r.bits(6) + 1 {
		m := mode{long: r.bits(1)}
		if r.bits(32) != 0 {
			return damaged("mode")
		}
		if m.mapping = r.bits(8); m.mapping >= len(d.mappings) {
			return damaged("mode")
		}
		d.modes = append(d.modes, m)
	}
	if r.bits(1) != 1 || r.over() {
		return damaged("header")
	}
	return nil
}

// Lengths returns a function that says how many samples each packet of a stream, one after
// the other, ends: Ogg gives the time of whole pages only. config is as New takes it.
func Lengths(config []byte) (func(packet []byte) int64, error) {
	made, err := New(config)
	if err != nil {
		return nil, err
	}
	d := made.(*decoder)
	last := 0
	return func(packet []byte) int64 {
		r := &reader{data: packet}
		if len(packet) == 0 || r.bits(1) != 0 {
			return 0
		}
		which := r.bits(bits.Len(uint(len(d.modes) - 1)))
		if which >= len(d.modes) {
			return 0
		}
		size := d.size[d.modes[which].long]
		n := int64(0)
		if last > 0 {
			n = int64(last/4 + size/4)
		}
		last = size
		return n
	}, nil
}

func (d *decoder) Decode(packet []byte) ([][]float32, error) {
	silent := func(err error) ([][]float32, error) {
		n := 0
		if d.ready {
			n = d.size[d.last] / 2
		}
		d.ready = false
		out := make([][]float32, d.channels)
		for i := range out {
			out[i] = d.out[i][:n]
			clear(out[i])
		}
		return out, err
	}
	r := &reader{data: packet}
	if len(packet) == 0 || r.bits(1) != 0 {
		return silent(damaged("packet"))
	}
	which := r.bits(bits.Len(uint(len(d.modes) - 1)))
	if which >= len(d.modes) {
		return silent(damaged("packet"))
	}
	m := d.modes[which]
	before, after := m.long, m.long
	if m.long == 1 {
		before, after = r.bits(1), r.bits(1)
	}
	half := d.size[m.long] / 2
	way := &d.mappings[m.mapping]

	// The floor of each channel is its rough spectrum, the residue what is within it.
	used := make([]bool, d.channels)
	for ch := range d.channels {
		used[ch] = d.floors[way.floors[way.mux[ch]]].read(r, d.books, &d.steps[ch])
	}
	heard := append([]bool(nil), used...)
	for _, p := range way.pairs {
		if used[p[0]] || used[p[1]] {
			used[p[0]], used[p[1]] = true, true
		}
	}
	for part, s := range way.residues {
		var planes [][]float32
		var skip []bool
		for ch := range d.channels {
			if way.mux[ch] == part {
				clear(d.spec[ch][:half])
				planes, skip = append(planes, d.spec[ch][:half]), append(skip, !used[ch])
			}
		}
		if len(planes) > 0 {
			d.residue(r, &d.residues[s], planes, skip)
		}
	}
	for i := len(way.pairs) - 1; i >= 0; i-- {
		a, b := d.spec[way.pairs[i][0]][:half], d.spec[way.pairs[i][1]][:half]
		for k, m := range a {
			v := b[k]
			switch {
			case m > 0 && v > 0:
				b[k] = m - v
			case m > 0:
				a[k], b[k] = m+v, m
			case v > 0:
				b[k] = m + v
			default:
				a[k], b[k] = m-v, m
			}
		}
	}

	n := 0
	overlap := min(before, d.last)
	if m.long == 0 {
		overlap = 0
	}
	if d.ready {
		n = d.size[d.last]/4 + half/2
	}
	out := make([][]float32, d.channels)
	for ch := range d.channels {
		x := d.spec[ch][:half]
		if heard[ch] {
			d.floors[way.floors[way.mux[ch]]].apply(x, &d.steps[ch])
		} else {
			clear(x)
		}
		d.transform[m.long].Inverse(d.block, x, 1, d.work)
		b := d.block[:half]
		if d.ready {
			// The last block's second half, from its middle, then this one's first half.
			o := d.out[ch][:cap(d.out[ch])]
			tail := d.tail[ch][:d.size[d.last]/2]
			w := d.window[overlap]
			flat := d.size[d.last]/4 - len(w)/2
			made := o[:n]
			copy(made, tail[:min(n, len(tail))])
			if flat >= 0 {
				mdct.Rise(made[flat:], b, w)
				copy(made[flat+len(w):], b[len(w)/2:half/2])
			}
			out[ch] = made
		} else {
			out[ch] = d.out[ch][:0]
		}
		// The second half: flat, then falling across the overlap with the next block.
		tail := d.tail[ch][:half]
		w := d.window[after]
		flat := half/2 - len(w)/2
		copy(tail[:flat], b[half/2:])
		mdct.Fall(tail[flat:], b, w)
		clear(tail[flat+len(w):])
	}
	d.last, d.ready = m.long, true
	return out, nil
}

// reader takes bits from the low end of each byte. Past the end it gives zeros.
type reader struct {
	data []byte
	at   int
	held uint64
	n    int
	past int
}

func (r *reader) fill() {
	for r.n <= 56 {
		if r.at < len(r.data) {
			r.held |= uint64(r.data[r.at]) << r.n
			r.at++
		} else {
			r.past += 8
		}
		r.n += 8
	}
}

func (r *reader) bits(n int) int {
	if r.n < n {
		r.fill()
	}
	v := r.held & (1<<n - 1)
	r.held >>= n
	r.n -= n
	return int(v)
}

func (r *reader) over() bool { return r.past > r.n }

// book is a Huffman code, and the vectors its symbols stand for.
type book struct {
	dims, entries int
	// quick looks 10 bits up at once: the entry and its length, or zero for longer codes,
	// which are found by their first bits in order.
	quick   []uint32
	codes   []uint32
	symbols []uint32
	vectors []float32
}

const quickBits = 10

func readBook(r *reader) (b book, err error) {
	bad := damaged("codebook")
	if r.bits(24) != 0x564342 {
		return b, bad
	}
	b.dims, b.entries = r.bits(16), r.bits(24)
	if b.dims == 0 || b.entries == 0 || b.entries > 1<<20 {
		return b, bad
	}
	lengths := make([]uint8, b.entries)
	if r.bits(1) == 0 {
		sparse := r.bits(1) == 1
		for i := range lengths {
			if !sparse || r.bits(1) == 1 {
				lengths[i] = uint8(r.bits(5) + 1)
			}
		}
	} else {
		length := r.bits(5) + 1
		for i := 0; i < b.entries; length++ {
			n := r.bits(bits.Len(uint(b.entries - i)))
			if n > b.entries-i || length > 32 {
				return b, bad
			}
			for range n {
				lengths[i] = uint8(length)
				i++
			}
			if r.over() {
				return b, bad
			}
		}
	}
	if r.over() {
		return b, bad
	}
	if err := b.code(lengths); err != nil {
		return b, err
	}
	kind := r.bits(4)
	if kind == 0 {
		return b, nil
	}
	if kind > 2 {
		return b, bad
	}
	least, step := float(r.bits(32)), float(r.bits(32))
	size := r.bits(4) + 1
	sequence := r.bits(1) == 1
	values := b.entries * b.dims
	if kind == 1 {
		values = 0
		for power(values+1, b.dims) <= b.entries {
			values++
		}
	}
	if values*size > len(r.data)*8 || b.entries*b.dims > 1<<22 {
		return b, bad
	}
	table := make([]float32, values)
	for i := range table {
		table[i] = least + float32(float32(r.bits(size))*step)
	}
	b.vectors = make([]float32, b.entries*b.dims)
	for e := range b.entries {
		var last float32
		divisor := 1
		for k := range b.dims {
			at := e*b.dims + k
			if kind == 1 {
				at = e / divisor % values
				divisor = min(divisor*values, 1<<40)
			}
			v := table[at] + last
			if sequence {
				last = v
			}
			b.vectors[e*b.dims+k] = v
		}
	}
	return b, nil
}

func power(x, n int) int {
	v := 1
	for range n {
		if v *= x; v > 1<<24 || v == 0 {
			return v
		}
		if x == 1 {
			return 1
		}
	}
	return v
}

func float(v int) float32 {
	m := float64(v & 0x1fffff)
	if v>>31&1 == 1 {
		m = -m
	}
	return float32(math.Ldexp(m, v>>21&0x3ff-788))
}

// code gives each entry its code: the lowest free one of its length, in order.
func (b *book) code(lengths []uint8) error {
	var free [33]uint32
	total := 0
	for i := range free {
		if i > 0 {
			free[i] = 1 << (32 - i)
		}
	}
	free[0] = 0
	started := false
	type one struct {
		code  uint32
		entry uint32
	}
	var long []one
	b.quick = make([]uint32, 1<<quickBits)
	for e, n := range lengths {
		if n == 0 {
			continue
		}
		total++
		var code uint32
		if !started {
			// The first takes all zeros and leaves a free branch at every length above it.
			started = true
			for i := int(n) + 1; i < 33; i++ {
				free[i] = 0
			}
		} else {
			at := int(n)
			for at > 0 && free[at] == 0 {
				at--
			}
			if at == 0 {
				return damaged("codebook")
			}
			code = free[at]
			free[at] = 0
			for i := at + 1; i <= int(n); i++ {
				free[i] = code + 1<<(32-i)
			}
		}
		if n <= quickBits {
			// Codes are read from their top bit; the reader's lowest bit comes first.
			for v := bits.Reverse32(code); v < 1<<quickBits; v += 1 << n {
				b.quick[v] = uint32(e)<<8 | uint32(n)
			}
		} else {
			long = append(long, one{code, uint32(e)<<8 | uint32(n)})
		}
	}
	if total == 1 {
		// A lone entry is written as a single bit, whichever.
		for i := range b.quick {
			if b.quick[i] == 0 {
				b.quick[i] = b.quick[0]
			}
		}
	}
	sortBy(long, func(a, c one) bool { return a.code < c.code })
	for _, o := range long {
		b.codes = append(b.codes, o.code)
		b.symbols = append(b.symbols, o.entry)
	}
	return nil
}

// entry reads one symbol, -1 for a code that doesn't exist or lies past the end.
func (b *book) entry(r *reader) int {
	if r.n < 32 {
		r.fill()
	}
	q := b.quick[r.held&(1<<quickBits-1)]
	if q == 0 {
		code := bits.Reverse32(uint32(r.held))
		lo, hi := 0, len(b.codes)
		for lo < hi {
			mid := (lo + hi) / 2
			if b.codes[mid] <= code {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo == 0 {
			return -1
		}
		q = b.symbols[lo-1]
		if n := q & 255; (code^b.codes[lo-1])>>(32-n) != 0 {
			return -1
		}
	}
	n := int(q & 255)
	r.held >>= n
	r.n -= n
	if r.over() {
		return -1
	}
	return int(q >> 8)
}
