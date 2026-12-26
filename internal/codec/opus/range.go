package opus

import "math/bits"

// reader is the range decoder both of Opus's halves read (RFC 6716, section 4.1). Symbols
// come from the front of the frame and raw bits from its back.
type reader struct {
	data     []byte
	at, back int
	window   uint64
	held     int
	total    int
	rng, val uint32
	unit     uint32
	last     byte
}

func newReader(data []byte) reader {
	r := reader{data: data, total: 9, rng: 128}
	r.last = r.next()
	r.val = r.rng - 1 - uint32(r.last>>1)
	r.normalize()
	return r
}

func (r *reader) next() byte {
	if r.at < len(r.data) {
		r.at++
		return r.data[r.at-1]
	}
	return 0
}

func (r *reader) normalize() {
	for r.rng <= 1<<23 {
		r.total += 8
		r.rng <<= 8
		sym := int(r.last)
		r.last = r.next()
		sym = (sym<<8 | int(r.last)) >> 1
		r.val = (r.val<<8 + uint32(255&^sym)) & (1<<31 - 1)
	}
}

// tell is how many bits have been read, rounded up; tellFrac counts eighths.
func (r *reader) tell() int { return r.total - bits.Len32(r.rng) }

func (r *reader) tellFrac() int {
	l := bits.Len32(r.rng)
	x := r.rng >> (l - 16)
	for range 3 {
		x = x * x >> 15
		b := x >> 16
		l = l<<1 | int(b)
		x >>= b
	}
	return r.total<<3 - l
}

func (r *reader) decode(ft uint32) uint32 {
	r.unit = r.rng / ft
	return ft - min(r.val/r.unit+1, ft)
}

func (r *reader) update(low, high, ft uint32) {
	s := r.unit * (ft - high)
	r.val -= s
	if low > 0 {
		r.rng = r.unit * (high - low)
	} else {
		r.rng -= s
	}
	r.normalize()
}

// bit reads a flag that is set once in 2^logp.
func (r *reader) bit(logp int) bool {
	s := r.rng >> logp
	set := r.val < s
	if set {
		r.rng = s
	} else {
		r.val -= s
		r.rng -= s
	}
	r.normalize()
	return set
}

// symbol reads by an inverse cumulative table that ends in 0 and is out of 2^scale.
func (r *reader) symbol(table []uint8, scale int) int {
	unit := r.rng >> scale
	s := r.rng
	for i, p := range table {
		t := s
		s = unit * uint32(p)
		if r.val >= s {
			r.val -= s
			r.rng = t - s
			r.normalize()
			return i
		}
	}
	return len(table) - 1
}

// uniform reads a number below ft.
func (r *reader) uniform(ft uint32) uint32 {
	ft--
	size := bits.Len32(ft)
	if size <= 8 {
		s := r.decode(ft + 1)
		r.update(s, s+1, ft+1)
		return s
	}
	size -= 8
	high := ft>>size + 1
	s := r.decode(high)
	r.update(s, s+1, high)
	return min(s<<size|r.raw(size), ft)
}

func (r *reader) raw(n int) uint32 {
	for r.held < n {
		if r.back < len(r.data) {
			r.back++
			r.window |= uint64(r.data[len(r.data)-r.back]) << r.held
		}
		r.held += 8
	}
	v := uint32(r.window & (1<<n - 1))
	r.window >>= n
	r.held -= n
	r.total += n
	return v
}

// laplace reads a coarse energy step.
func (r *reader) laplace(fs uint32, decay uint32) int {
	fm := r.decode(1 << 15)
	var low uint32
	v := 0
	if fm >= fs {
		v++
		low = fs
		fs = (32768-32-fs)*(16384-decay)>>15 + 1
		for fs > 1 && fm >= low+2*fs {
			fs *= 2
			low += fs
			fs = (fs-2)*decay>>15 + 1
			v++
		}
		if fs <= 1 {
			d := (fm - low) >> 1
			v += int(d)
			low += 2 * d
		}
		if fm < low+fs {
			v = -v
		} else {
			low += fs
		}
	}
	r.update(low, min(low+fs, 32768), 32768)
	return v
}
