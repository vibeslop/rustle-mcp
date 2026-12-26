package ac3

import (
	"math"
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// frame is what blocks of one frame take over from the ones before.
type frame struct {
	Header
	n    int // of full channels
	ch   [7]channel
	gain [2]float32 // against loud and quiet passages; the second is of a second programme

	coupled  bool
	begin    int // cplbegf
	from, to int // the coupled frequencies
	joined   [18]bool
	phases   bool
	turned   [18]bool
	sums     [4]bool // rematrixing
	sumBands int

	slow, fast, slowGain, knee, floor, coarse int
	fastLeak, slowLeak                        int

	// The rest is Digital Plus's.
	couplings            [6][2]bool // whether each block says how it couples, and whether it does
	transform            [7]bool    // the adaptive hybrid transform
	snrKind, fineSNR     int
	switches, dithers    bool
	models, gains        bool
	deltas, skips        bool
	extending            bool
	copyFrom             int
	extendFrom, extendTo int // in bands of 12
	extendJoined         [18]bool
	firstLeak            bool
}

type channel struct {
	used     bool // coupled
	short    bool
	dither   bool
	strategy [6]uint8
	end      int
	exps     [block + 4]uint8
	fine     int // the offsets that choose how finely it is coded
	fastGain int
	delta    int
	segments int
	segment  [8][3]int
	coupling [18]float32
	sent     bool // coupling coordinates, in this frame
	coef     [block]float32

	extended      bool
	extension     [18]float32
	blend         [18][2]float32
	extensionSent bool
	notch         int // spxattencod plus 1

	ahead *[6][block]float32 // all blocks, from the hybrid transform
}

func (d *decoder) one(h Header, data []byte) (err error) {
	defer codec.Rescue(&err)
	if len(data) < h.Size {
		return errFrame
	}
	f := &d.frame
	was := f.ch
	*f = frame{Header: h, n: full[h.mode], gain: [2]float32{1, 1}, firstLeak: true}
	for c := range f.ch { // Only to use its memory again.
		f.ch[c].ahead = was[c].ahead
	}
	f.ch[low].end = 7
	d.r = bitstream.Reader{Data: data}
	if h.plus {
		f.joined = [18]bool{8: true, 10: true, 11: true, 13: true, 14: true, 15: true, 16: true, 17: true}
		f.extendJoined = [18]bool{8: true, 10: true, 12: true, 14: true, 16: true}
		f.plusInfo(&d.r)
		f.plusFrame(&d.r)
	} else {
		f.info(&d.r)
	}
	places := h.places()
	for b := range h.Blocks {
		if err := d.audio(b); err != nil {
			return err
		}
		if d.r.Over() {
			return errFrame
		}
		for c := range f.ch {
			if c == coupling || c >= f.n && c < low || c == low && !f.low {
				continue
			}
			ch := &f.ch[c]
			gain := f.gain[0]
			if f.mode == 0 && c == 1 {
				gain = f.gain[1]
			}
			for i := range ch.coef {
				ch.coef[i] *= -2 * gain
			}
			d.sound(c, places[c], &ch.coef, ch.short)
		}
	}
	return nil
}

func optional(r *bitstream.Reader, n int) {
	if r.Flag() {
		r.U(n)
	}
}

// info is the rest of an AC-3 frame's header, none of which matters here.
func (f *frame) info(r *bitstream.Reader) {
	r.At = 40 + 5 + 3 + 3
	if f.mode&1 != 0 && f.mode != 1 {
		r.U(2)
	}
	if f.mode&4 != 0 {
		r.U(2)
	}
	if f.mode == 2 {
		r.U(2)
	}
	r.U(1)
	for range 1 + b2i(f.mode == 0) {
		r.U(5)
		optional(r, 8)
		optional(r, 8)
		optional(r, 7)
	}
	r.U(2)
	optional(r, 14)
	optional(r, 14)
	if r.Flag() {
		r.At += (int(r.U(6)) + 1) * 8
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// plusInfo steps over the rest of a Digital Plus frame's header.
func (f *frame) plusInfo(r *bitstream.Reader) {
	six := f.Blocks == 6
	r.At = 16 + 2 + 3 + 11 + 2 + 2 + 3 + 1 + 5
	r.U(5)
	optional(r, 8)
	if f.mode == 0 {
		r.U(5)
		optional(r, 8)
	}
	if r.Flag() { // How to mix it.
		if f.mode > 2 {
			r.U(2)
			if f.mode&1 != 0 {
				r.U(6)
			}
		}
		if f.mode&4 != 0 {
			r.U(6)
		}
		if f.low {
			optional(r, 5)
		}
		if f.kind == 0 {
			optional(r, 6)
			if f.mode == 0 {
				optional(r, 6)
			}
			optional(r, 6)
			switch r.U(2) {
			case 1:
				r.U(5)
			case 2:
				r.U(12)
			case 3:
				r.At += (int(r.U(5)) + 2) * 8
			}
			if f.mode < 2 {
				for range 2 - f.mode {
					optional(r, 14)
				}
			}
			if r.Flag() {
				if f.Blocks == 1 {
					r.U(5)
				} else {
					for range f.Blocks {
						optional(r, 5)
					}
				}
			}
		}
	}
	if r.Flag() { // What it is.
		r.U(5)
		if f.mode == 2 {
			r.U(4)
		}
		if f.mode >= 6 {
			r.U(2)
		}
		optional(r, 8)
		if f.mode == 0 {
			optional(r, 8)
		}
		if r.Data[4]>>6 != 3 {
			r.U(1)
		}
	}
	if f.kind == 0 && !six {
		r.U(1)
	}
	if f.kind == 2 && (six || r.Flag()) {
		r.U(6)
	}
	if r.Flag() {
		r.At += (int(r.U(6)) + 1) * 8
	}
}

// plusFrame reads what Digital Plus says once for all blocks.
func (f *frame) plusFrame(r *bitstream.Reader) {
	six := f.Blocks == 6
	each, hybrid := true, false
	if six {
		each, hybrid = r.Flag(), r.Flag()
	}
	f.snrKind = int(r.U(2))
	quiet := r.Flag()
	f.switches, f.dithers, f.models, f.gains, f.deltas, f.skips = r.Flag(), r.Flag(), r.Flag(), r.Flag(), r.Flag(), r.Flag()
	notches := r.Flag()
	count := 0
	if f.mode > 1 {
		for b := range f.Blocks {
			told := b == 0 || r.Flag()
			on := b > 0 && f.couplings[b-1][1]
			if told {
				on = r.Flag()
			}
			f.couplings[b] = [2]bool{told, on}
			count += b2i(on)
		}
	}
	strategy := func(c int) {
		for b, s := range strategies[r.U(5)] {
			f.ch[c].strategy[b] = uint8(s - '0')
		}
	}
	if each {
		for b := range f.Blocks {
			if f.couplings[b][1] {
				f.ch[coupling].strategy[b] = uint8(r.U(2))
			}
			for c := range f.n {
				f.ch[c].strategy[b] = uint8(r.U(2))
			}
		}
	} else {
		if count > 0 {
			strategy(coupling)
		}
		for c := range f.n {
			strategy(c)
		}
	}
	if f.low {
		for b := range f.Blocks {
			f.ch[low].strategy[b] = uint8(r.U(1))
		}
	}
	if f.kind == 0 && (six || r.Flag()) {
		r.At += 5 * f.n
	}
	if hybrid {
		// Only for a channel whose exponents hold for the whole frame.
		once := func(c int) bool {
			times := 0
			for b, s := range f.ch[c].strategy {
				times += b2i(s != 0 || c == coupling && f.couplings[b][0])
			}
			return times == 1
		}
		if count == 6 && once(coupling) {
			f.transform[coupling] = r.Flag()
		}
		for c := range f.n {
			if once(c) {
				f.transform[c] = r.Flag()
			}
		}
		if f.low && once(low) {
			f.transform[low] = r.Flag()
		}
	}
	if f.snrKind == 0 {
		f.coarse, f.fineSNR = int(r.U(6)), int(r.U(4))
	}
	if quiet { // Repairs to what sounds ahead of a bang, which are left undone.
		for range f.n {
			optional(r, 18)
		}
	}
	if notches {
		for c := range f.n {
			if r.Flag() {
				f.ch[c].notch = int(r.U(5)) + 1
			}
		}
	}
	if f.Blocks != 1 && r.Flag() {
		r.At += (f.Blocks - 1) * (4 + bits.Len(uint(f.Size/2-1)))
	}
}

// audio reads a block and leaves the channels' frequencies in coef.
func (d *decoder) audio(b int) error {
	f, r := &d.frame, &d.r
	for c := range f.n {
		f.ch[c].short = f.plus && f.switches && r.Flag() || !f.plus && r.Flag()
	}
	for c := range f.n {
		f.ch[c].dither = f.plus && !f.dithers || r.Flag()
	}
	for i := range 1 + b2i(f.mode == 0) {
		if r.Flag() {
			v := int(r.U(8))
			f.gain[i] = float32(math.Ldexp(float64(v&31|32)/64, int(int8(v))>>5+1))
		}
	}
	if f.plus {
		if err := d.extension(b); err != nil {
			return err
		}
	}
	if err := d.couple(b); err != nil {
		return err
	}
	// In stereo, sums and differences may stand for left and right.
	if f.mode == 2 {
		if f.plus && b == 0 || r.Flag() {
			f.sumBands = 4
			switch {
			case f.coupled:
				f.sumBands = 4 - b2i(f.begin < 3) - b2i(f.begin < 1)
			case f.extending:
				f.sumBands = 4 - b2i(f.extendFrom < 4)
			}
			f.sums = [4]bool{}
			for i := range f.sumBands {
				f.sums[i] = r.Flag()
			}
		}
	}
	if err := d.exponents(b); err != nil {
		return err
	}
	d.allocation(b)
	if f.skips || !f.plus {
		if r.Flag() {
			r.At += int(r.U(9)) * 8
		}
	}
	if r.Over() {
		return errFrame
	}
	if err := d.mantissas(b); err != nil {
		return err
	}
	if f.mode == 2 {
		end := min(f.ch[0].end, f.ch[1].end)
		for i := range f.sumBands {
			if !f.sums[i] {
				continue
			}
			x, y := &f.ch[0].coef, &f.ch[1].coef
			for k := [4]int{13, 25, 37, 61}[i]; k < min(end, [4]int{25, 37, 61, block}[i]); k++ {
				x[k], y[k] = x[k]+y[k], x[k]-y[k]
			}
		}
	}
	for c := range f.n {
		if f.extending && f.ch[c].extended {
			d.extend(&f.ch[c])
		}
	}
	return nil
}

// coordinate is a scale, of a few bits above and some shifts below one.
func coordinate(r *bitstream.Reader, size, master int) float32 {
	exponent := int(r.U(4))
	v := float64(r.U(size))
	if exponent == 15 {
		v *= 2
	} else {
		v += float64(int(1) << size)
	}
	return float32(math.Ldexp(v, -size-1-exponent-3*master))
}

// couple reads which channels share their upper frequencies, and each one's part of them.
func (d *decoder) couple(b int) error {
	f, r := &d.frame, &d.r
	told := false
	if f.plus {
		told, f.coupled = f.couplings[b][0], f.couplings[b][1]
	} else if told = r.Flag(); told {
		f.coupled = r.Flag()
	} else if b == 0 {
		return errFrame
	}
	if told && !f.coupled {
		for c := range f.n {
			f.ch[c].used, f.ch[c].sent = false, false
		}
		f.firstLeak, f.phases = true, false
	}
	if told && f.coupled {
		if f.plus && r.Flag() {
			return errEnhancedCoupling
		}
		if f.mode < 2 {
			return errFrame
		}
		for c := range f.n {
			f.ch[c].used = f.plus && f.mode == 2 || r.Flag()
		}
		if f.mode == 2 {
			f.phases = r.Flag()
		}
		f.begin = int(r.U(4))
		end := 0
		if f.extending {
			end = f.extendFrom - 4
		} else {
			end = int(r.U(4))
		}
		if f.begin > end+2 {
			return errFrame
		}
		f.from, f.to = 37+12*f.begin, 37+12*(end+3)
		if !f.plus || r.Flag() {
			for i := f.begin + 1; i < end+3; i++ {
				f.joined[i] = r.Flag()
			}
		}
	}
	if !f.coupled {
		return nil
	}
	bands := 1
	for i := f.begin + 1; i < (f.to-37)/12; i++ {
		bands += b2i(!f.joined[i])
	}
	fresh := false
	for c := range f.n {
		ch := &f.ch[c]
		if !ch.used {
			ch.sent = false
			continue
		}
		if f.plus && !ch.sent || r.Flag() {
			ch.sent, fresh = true, true
			master := int(r.U(2))
			for i := range bands {
				ch.coupling[i] = 8 * coordinate(r, 4, master)
			}
		} else if b == 0 {
			return errFrame
		}
	}
	if f.phases && fresh {
		for i := range bands {
			f.turned[i] = r.Flag()
		}
	}
	return nil
}

// exponents reads how small each frequency is, in steps of six decibels.
func (d *decoder) exponents(b int) error {
	f, r := &d.frame, &d.r
	if !f.plus {
		if f.coupled {
			f.ch[coupling].strategy[b] = uint8(r.U(2))
		}
		for c := range f.n {
			f.ch[c].strategy[b] = uint8(r.U(2))
		}
		if f.low {
			f.ch[low].strategy[b] = uint8(r.U(1))
		}
	}
	for c := range f.n {
		ch := &f.ch[c]
		switch {
		case ch.used:
			ch.end = f.from
		case f.extending && ch.extended:
			ch.end = 25 + 12*f.extendFrom
		case ch.strategy[b] != 0:
			v := int(r.U(6))
			if v > 60 {
				return errFrame
			}
			ch.end = 37 + 3*(v+12)
		}
		if b == 0 && ch.strategy[b] == 0 {
			return errFrame
		}
	}
	read := func(ch *channel, from, groups, size, first int) error {
		at, now := from, first
		for range groups {
			v := int(r.U(7))
			if v > 124 {
				return errFrame
			}
			for _, by := range [3]int{v / 25, v / 5 % 5, v % 5} {
				if now += by - 2; now < 0 || now > 24 {
					return errFrame
				}
				for range size {
					if at < len(ch.exps) {
						ch.exps[at] = uint8(now)
					}
					at++
				}
			}
		}
		return nil
	}
	if s := f.ch[coupling].strategy[b]; f.coupled && s != 0 {
		size := 1 << (s - 1)
		first := int(r.U(4)) * 2
		if err := read(&f.ch[coupling], f.from, (f.to-f.from)/(3*size), size, first); err != nil {
			return err
		}
	}
	for c := range f.ch {
		ch := &f.ch[c]
		s := ch.strategy[b]
		if s == 0 || c == coupling || c >= f.n && c < low || c == low && !f.low {
			continue
		}
		size := 1 << (s - 1)
		ch.exps[0] = uint8(r.U(4))
		if err := read(ch, 1, (ch.end-1+3*size-3)/(3*size), size, int(ch.exps[0])); err != nil {
			return err
		}
		if c != low {
			r.U(2)
		}
	}
	return nil
}

// allocation reads what says how finely everything is coded.
func (d *decoder) allocation(b int) {
	f, r := &d.frame, &d.r
	if f.plus && !f.models {
		f.slow, f.fast, f.slowGain, f.knee, f.floor = 2, 1, 1, 2, 7
	} else if r.Flag() {
		f.slow, f.fast, f.slowGain, f.knee, f.floor = int(r.U(2)), int(r.U(2)), int(r.U(2)), int(r.U(2)), int(r.U(3))
	}
	// all calls fn for the shared channel, if there is one, and then the rest.
	all := func(fn func(ch *channel)) {
		if f.coupled {
			fn(&f.ch[coupling])
		}
		for c := range f.n {
			fn(&f.ch[c])
		}
		if f.low {
			fn(&f.ch[low])
		}
	}
	switch {
	case !f.plus:
		if r.Flag() {
			f.coarse = int(r.U(6))
			all(func(ch *channel) { ch.fine, ch.fastGain = int(r.U(4)), int(r.U(3)) })
		}
	case f.snrKind == 0:
		all(func(ch *channel) { ch.fine = f.fineSNR })
	case b == 0 || r.Flag():
		f.coarse = int(r.U(6))
		if f.snrKind == 1 {
			v := int(r.U(4))
			for c := range f.ch {
				f.ch[c].fine = v
			}
		} else {
			all(func(ch *channel) { ch.fine = int(r.U(4)) })
		}
	}
	if f.plus {
		if f.gains && r.Flag() {
			all(func(ch *channel) { ch.fastGain = int(r.U(3)) })
		} else {
			all(func(ch *channel) { ch.fastGain = 4 })
		}
		if f.kind == 0 {
			optional(r, 10)
		}
	}
	if f.coupled && (f.plus && f.firstLeak || r.Flag()) {
		f.firstLeak = false
		f.fastLeak, f.slowLeak = int(r.U(3))<<8+768, int(r.U(3))<<8+768
	}
	if (f.deltas || !f.plus) && r.Flag() {
		list := []*channel{}
		if f.coupled {
			list = append(list, &f.ch[coupling])
		}
		for c := range f.n {
			list = append(list, &f.ch[c])
		}
		for _, ch := range list {
			if ch.delta = int(r.U(2)); ch.delta > 1 {
				ch.segments = 0
			}
		}
		for _, ch := range list {
			if ch.delta == 1 {
				ch.segments = int(r.U(3)) + 1
				for i := range ch.segments {
					ch.segment[i] = [3]int{int(r.U(5)), int(r.U(4)), int(r.U(3))}
				}
			}
		}
	}
}

// bandOf is the band of the masking curve each frequency is in.
var bandOf = func() (t [block]uint8) {
	for b := range 50 {
		for i := int(bandStart[b]); i < int(bandStart[b+1]); i++ {
			t[i] = uint8(b)
		}
	}
	return t
}()

// fineness works out how finely each frequency from..end is coded: what the loud ones around
// it leave audible (6.2.2).
func (f *frame) fineness(c, from, end int, table *[64]uint8, out *[block]uint8) {
	ch := &f.ch[c]
	offset := ((f.coarse-15)<<4 + ch.fine) << 2
	if offset == -960 {
		clear(out[from:end])
		return
	}
	first, last := int(bandOf[from]), int(bandOf[end-1])+1
	var level, mask [50]int
	for b := first; b < last; b++ {
		stop := min(int(bandStart[b+1]), end)
		at := max(int(bandStart[b]), from)
		v := 3072 - int(ch.exps[at])<<7
		for at++; at < stop; at++ {
			w := 3072 - int(ch.exps[at])<<7
			v = max(v, w) + int(louder[min(max(v-w, w-v)>>1, 255)])
		}
		level[b] = v
	}
	slow, fast := []int{0x0f, 0x11, 0x13, 0x15}[f.slow], []int{0x3f, 0x53, 0x67, 0x7b}[f.fast]
	slowGain, fastGain := []int{0x540, 0x4d8, 0x478, 0x410}[f.slowGain], 0x80*(ch.fastGain+1)
	knee := []int{0, 0x700, 0x900, 0xb00}[f.knee]
	floor := []int{0x2f0, 0x2b0, 0x270, 0x230, 0x1f0, 0x170, 0x0f0, -2048}[f.floor]
	begin := first
	fastLeak, slowLeak := f.fastLeak, f.slowLeak
	if first == 0 {
		reach := 0 // how much less is masked where the next band is much louder
		lower := func(b int) {
			if last == 7 && b == 6 {
				return
			}
			switch now, next := level[b], level[b+1]; {
			case b >= 20:
				reach = max(0, reach-128)
			case now+256 == next:
				reach = 384 - 64*b2i(b >= 7)
			case now > next:
				reach = max(0, reach-64)
			}
		}
		for b := range 2 {
			lower(b)
			mask[b] = level[b] - fastGain - reach
		}
		begin = 7
		for b := 2; b < 7; b++ {
			lower(b)
			fastLeak, slowLeak = level[b]-fastGain, level[b]-slowGain
			mask[b] = fastLeak - reach
			if !(last == 7 && b == 6) && level[b] <= level[b+1] {
				begin = b + 1
				break
			}
		}
		for b := begin; b < min(last, 22); b++ {
			lower(b)
			fastLeak = max(fastLeak-fast, level[b]-fastGain)
			slowLeak = max(slowLeak-slow, level[b]-slowGain)
			mask[b] = max(fastLeak-reach, slowLeak)
		}
		begin = 22
	}
	for b := begin; b < last; b++ {
		fastLeak = max(fastLeak-fast, level[b]-fastGain)
		slowLeak = max(slowLeak-slow, level[b]-slowGain)
		mask[b] = max(fastLeak, slowLeak)
	}
	for b := first; b < last; b++ {
		if level[b] < knee {
			mask[b] += (knee - level[b]) >> 2
		}
		mask[b] = max(mask[b], int(audible[f.code][b]))
	}
	b := 0
	for _, s := range ch.segment[:ch.segments] {
		b += s[0]
		by := (s[2] - 4) << 7
		if s[2] >= 4 {
			by = (s[2] - 3) << 7
		}
		for range s[1] {
			if b < 50 {
				mask[b] += by
			}
			b++
		}
	}
	for b := first; b < last; b++ {
		m := max(0, mask[b]-offset-floor)&0x1fe0 + floor
		for i := max(from, int(bandStart[b])); i < min(end, int(bandStart[b+1])); i++ {
			out[i] = table[min(max((3072-int(ch.exps[i])<<7-m)>>5, 0), 63)]
		}
	}
}
