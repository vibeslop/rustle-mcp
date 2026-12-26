package opus

import (
	"math/bits"
	"slices"
)

// SILK is Opus's speech half: a voice as a pitch, a filter and what is left (RFC 6716,
// section 4.2). Its arithmetic is in whole numbers, so that every decoder agrees; names end
// in the number of fraction bits, as in the RFC.

type silk struct {
	// channels is how many the output has, coded how many the last packet had.
	channels, coded int
	voice           [2]voice
	middleOnly      bool
	stereo          struct {
		predictor [2]int32
		mid, side [2]int16
	}
	work [2][322]int16
}

// voice is one coded channel: the only one, or the middle or side of a pair.
type voice struct {
	khz, subframes, sub, frame, memory, order int
	fresh                                     bool
	gainIndex                                 int
	gain16                                    int32
	filter14                                  [16]int32
	past                                      [480]int16
	lsf15                                     [16]int32
	wasVoiced                                 bool
	lagIndex                                  int
	active, spare                             [3]bool
	spares                                    bool
	book                                      *lsfBook
	resample                                  resampler
}

type lsfBook struct {
	order                                      int
	step16                                     int32
	first, firstCDF, residual, choose, predict []uint8
	apart                                      []int16
}

var narrow = &lsfBook{10, 11797, lsfNB, lsfCDFNB, lsfResidualNB, lsfSelectNB, lsfPredNB, lsfMinNB}
var wide = &lsfBook{16, 9830, lsfWB, lsfCDFWB, lsfResidualWB, lsfSelectWB, lsfPredWB, lsfMinWB}

// indices are a frame's symbols, before they mean anything.
type indices struct {
	voiced       bool
	kind, offset int
	gains        [4]int
	lsf          [17]int
	interpolate  int
	lag, contour int
	period       int
	ltp          [4]int
	scale        int
	seed         int32
}

const (
	alone = iota
	aloneUnscaled
	following
)

func newSILK(channels int) *silk {
	s := &silk{channels: channels}
	s.reset()
	return s
}

func (s *silk) reset() {
	s.voice = [2]voice{}
	for i := range s.voice {
		s.voice[i].fresh, s.voice[i].gain16 = true, 1<<16
	}
	s.middleOnly = false
	s.stereo.predictor, s.stereo.mid, s.stereo.side = [2]int32{}, [2]int16{}, [2]int16{}
	s.coded = 0
}

var cdf3 = []uint8{171, 85, 0}
var cdf4 = []uint8{192, 128, 64, 0}
var cdf5 = []uint8{205, 154, 102, 51, 0}
var cdf6 = []uint8{213, 171, 128, 85, 43, 0}
var cdf8 = []uint8{224, 192, 160, 128, 96, 64, 32, 0}
var spareCDF = [2][]uint8{{203, 150, 0}, {215, 195, 166, 125, 110, 82, 0}}
var middleCDF = []uint8{64, 0}
var activeCDF = []uint8{232, 158, 10, 0}
var idleCDF = []uint8{230, 0}
var lsfMoreCDF = []uint8{100, 40, 16, 7, 3, 1, 0}
var interpolateCDF = []uint8{243, 221, 192, 181, 0}
var scaleCDF = []uint8{128, 64, 0}
var lowBitCDF = []uint8{120, 0}

// decode reads the SILK part of an Opus frame of ms milliseconds, coded at khz, and writes
// it at 48 kHz to out, a slice per channel.
func (s *silk) decode(r *reader, out [][]float32, ms, khz, coded int) {
	if coded > s.coded {
		fresh := voice{fresh: true, gain16: 1 << 16}
		s.voice[1] = fresh
	}
	wasStereo := coded == 1 && s.coded == 2 && s.voice[0].khz == khz
	frames, subframes := 1, 4
	switch ms {
	case 10:
		subframes = 2
	case 40, 60:
		frames = ms / 20
	}
	for i := range coded {
		s.voice[i].setup(khz, subframes)
	}
	if s.channels == 2 && coded == 2 && s.coded == 1 {
		s.stereo.predictor, s.stereo.side = [2]int32{}, [2]int16{}
		s.voice[1].resample = s.voice[0].resample
	}
	s.coded = coded

	for i := range coded {
		v := &s.voice[i]
		for f := range frames {
			v.active[f] = r.bit(1)
		}
		v.spares = r.bit(1)
	}
	for i := range coded {
		v := &s.voice[i]
		v.spare = [3]bool{}
		if v.spares {
			which := 1
			if frames > 1 {
				which = r.symbol(spareCDF[frames-2], 8) + 1
			}
			for f := range frames {
				v.spare[f] = which>>f&1 == 1
			}
		}
	}
	// Spare copies of the last packet, for when it was lost: read past them.
	var pulses [336]int32
	for f := range frames {
		for i := range coded {
			v := &s.voice[i]
			if !v.spare[f] {
				continue
			}
			if coded == 2 && i == 0 {
				readPredictor(r)
				if !s.voice[1].spare[f] {
					r.symbol(middleCDF, 8)
				}
			}
			how := alone
			if f > 0 && v.spare[f-1] {
				how = following
			}
			var x indices
			v.read(r, &x, true, how)
			readPulses(r, pulses[:], &x, v.frame)
		}
	}

	at := 0
	for f := range frames {
		var predictor [2]int32
		middleOnly := false
		if coded == 2 {
			predictor = readPredictor(r)
			if !s.voice[1].active[f] {
				middleOnly = r.symbol(middleCDF, 8) == 1
			}
			if !middleOnly && s.middleOnly {
				v := &s.voice[1]
				v.past, v.filter14 = [480]int16{}, [16]int32{}
				v.gainIndex, v.fresh = 10, true
			}
		}
		n := s.voice[0].frame
		for i := range coded {
			v := &s.voice[i]
			sound := s.work[i][2 : 2+n]
			if i == 1 && middleOnly {
				clear(sound)
				continue
			}
			how := following
			if f == 0 {
				how = alone
			} else if i == 1 && s.middleOnly {
				how = aloneUnscaled
			}
			var x indices
			v.read(r, &x, v.active[f], how)
			readPulses(r, pulses[:], &x, n)
			v.synthesize(&x, pulses[:n], sound, how)
			copy(v.past[:], v.past[n:v.memory])
			copy(v.past[v.memory-n:], sound)
		}
		if s.channels == 2 && coded == 2 {
			s.leftRight(predictor, khz, n)
		} else {
			copy(s.work[0][:2], s.stereo.mid[:])
			copy(s.stereo.mid[:], s.work[0][n:n+2])
		}
		made := n * 48 / khz
		for i := range min(coded, s.channels) {
			s.voice[i].resample.run(out[i][at:at+made], s.work[i][1:1+n], khz)
		}
		if s.channels == 2 && coded == 1 {
			if wasStereo {
				s.voice[1].resample.run(out[1][at:at+made], s.work[0][1:1+n], khz)
			} else {
				copy(out[1][at:at+made], out[0][at:at+made])
			}
		}
		s.middleOnly = middleOnly
		at += made
	}
}

func (v *voice) setup(khz, subframes int) {
	v.subframes, v.sub = subframes, 5*khz
	v.frame = subframes * v.sub
	if v.khz == khz {
		return
	}
	v.khz, v.memory = khz, 20*khz
	v.order, v.book = 10, narrow
	if khz == 16 {
		v.order, v.book = 16, wide
	}
	v.fresh, v.gainIndex = true, 10
	v.past, v.filter14 = [480]int16{}, [16]int32{}
	v.resample = resampler{}
}

// read reads a frame's side information (section 4.2.7).
func (v *voice) read(r *reader, x *indices, active bool, how int) {
	var kind int
	if active {
		kind = r.symbol(activeCDF, 8) + 2
	} else {
		kind = r.symbol(idleCDF, 8)
	}
	x.kind, x.offset = kind>>1, kind&1
	x.voiced = x.kind == 2
	if how == following {
		x.gains[0] = r.symbol(deltaGainCDF, 8)
	} else {
		x.gains[0] = r.symbol(gainCDF[x.kind][:], 8) << 3
		x.gains[0] += r.symbol(cdf8, 8)
	}
	for i := 1; i < v.subframes; i++ {
		x.gains[i] = r.symbol(deltaGainCDF, 8)
	}
	b := v.book
	half := x.kind >> 1 * 32
	x.lsf[0] = r.symbol(b.firstCDF[half:half+32], 8)
	for i := range b.order {
		entry := b.choose[(x.lsf[0]*b.order+i)/2] >> (i & 1 * 4)
		at := int(entry>>1&7) * 9
		q := r.symbol(b.residual[at:at+9], 8)
		if q == 0 {
			q -= r.symbol(lsfMoreCDF, 8)
		} else if q == 8 {
			q += r.symbol(lsfMoreCDF, 8)
		}
		x.lsf[1+i] = q - 4
	}
	x.interpolate = 4
	if v.subframes == 4 {
		x.interpolate = r.symbol(interpolateCDF, 8)
	}
	if x.voiced {
		delta := 0
		if how == following && v.wasVoiced {
			delta = r.symbol(pitchDeltaCDF, 8)
		}
		if delta > 0 {
			x.lag = v.lagIndex + delta - 9
		} else {
			x.lag = r.symbol(pitchLagCDF, 8) * (v.khz >> 1)
			low := cdf4
			if v.khz == 12 {
				low = cdf6
			} else if v.khz == 16 {
				low = cdf8
			}
			x.lag += r.symbol(low, 8)
		}
		v.lagIndex = x.lag
		contour := contourCDF
		switch {
		case v.khz == 8 && v.subframes == 4:
			contour = contourNBCDF
		case v.khz == 8:
			contour = contourNB10CDF
		case v.subframes == 2:
			contour = contour10CDF
		}
		x.contour = r.symbol(contour, 8)
		x.period = r.symbol(ltpIndexCDF, 8)
		gains := [3][]uint8{ltpGainCDF0, ltpGainCDF1, ltpGainCDF2}[x.period]
		for i := range v.subframes {
			x.ltp[i] = r.symbol(gains, 8)
		}
		if how == alone {
			x.scale = r.symbol(scaleCDF, 8)
		}
	}
	v.wasVoiced = x.voiced
	x.seed = int32(r.symbol(cdf4, 8))
}

// readPulses reads the excitation: how many pulses each 16 samples have, then where they
// are by halving, then the low bits of big ones, then the signs.
func readPulses(r *reader, pulses []int32, x *indices, n int) {
	rate := r.symbol(rateCDF[x.kind>>1][:], 8)
	blocks := (n + 15) >> 4
	var sums, lows [20]int
	for i := range blocks {
		sums[i] = r.symbol(pulsesCDF[rate][:], 8)
		for sums[i] == 17 {
			lows[i]++
			table := pulsesCDF[9][:]
			if lows[i] == 10 {
				table = table[1:]
			}
			sums[i] = r.symbol(table, 8)
		}
	}
	for i := range blocks {
		p := pulses[i*16 : i*16+16]
		if sums[i] == 0 {
			clear(p)
			continue
		}
		halve(r, p, sums[i])
	}
	for i := range blocks {
		if lows[i] == 0 {
			continue
		}
		p := pulses[i*16 : i*16+16]
		for k := range p {
			for range lows[i] {
				p[k] = p[k]<<1 + int32(r.symbol(lowBitCDF, 8))
			}
		}
		sums[i] |= lows[i] << 5
	}
	signs := signCDF[7*(x.offset+x.kind<<1):]
	for i := range blocks {
		if sums[i] == 0 {
			continue
		}
		table := [2]uint8{signs[min(sums[i]&31, 6)], 0}
		p := pulses[i*16 : i*16+16]
		for k := range p {
			if p[k] > 0 && r.symbol(table[:], 8) == 0 {
				p[k] = -p[k]
			}
		}
	}
}

func halve(r *reader, p []int32, sum int) {
	if len(p) == 1 {
		p[0] = int32(sum)
		return
	}
	if sum == 0 {
		clear(p)
		return
	}
	table := shell0
	switch len(p) {
	case 16:
		table = shell3
	case 8:
		table = shell2
	case 4:
		table = shell1
	}
	first := r.symbol(table[shellOffsets[sum]:], 8)
	halve(r, p[:len(p)/2], first)
	halve(r, p[len(p)/2:], sum-first)
}

func readPredictor(r *reader) (p [2]int32) {
	joint := r.symbol(stereoJointCDF, 8)
	high := [2]int{joint / 5, joint % 5}
	for i := range 2 {
		at := 3*high[i] + r.symbol(cdf3, 8)
		part := int32(r.symbol(cdf5, 8))
		low := stereoLevels[at]
		p[i] = low + mulWB(stereoLevels[at+1]-low, 6554)*(2*part+1)
	}
	p[0] -= p[1]
	return p
}

// The reference's fixed-point operations: W is a 32-bit factor, B the low 16 bits of one.
func mulWB(a, b int32) int32 { return int32(int64(a) * int64(int16(b)) >> 16) }
func mulWW(a, b int32) int32 { return int32(int64(a) * int64(b) >> 16) }
func mulMM(a, b int32) int32 { return int32(int64(a) * int64(b) >> 32) }

func round(a int32, n int) int32 { return (a>>(n-1) + 1) >> 1 }

func round64(a int64, n int) int32 { return int32((a>>(n-1) + 1) >> 1) }

func sat16(a int32) int16 { return int16(max(-32768, min(32767, a))) }

func headroom(a int32) int { return bits.LeadingZeros32(uint32(max(a, -a))) - 1 }

func shiftSat(a int32, n int) int32 {
	return int32(max(-1<<31, min(1<<31-1, int64(a)<<min(n, 31))))
}

func inverse(b int32, q int) int32 {
	h := headroom(b)
	n := b << h
	inv := (1<<31 - 1) >> 2 / (n >> 16)
	v := inv << 16
	e := (1<<29 - mulWB(n, inv)) << 3
	v += mulWW(e, inv)
	return toQ(v, 61-h-q)
}

func divide(a, b int32, q int) int32 {
	ha, hb := headroom(a), headroom(b)
	na, nb := a<<ha, b<<hb
	inv := (1<<31 - 1) >> 2 / (nb >> 16)
	v := mulWB(na, inv)
	na -= mulMM(nb, v) << 3
	v += mulWB(na, inv)
	return toQ(v, 29+ha-hb-q)
}

func toQ(v int32, shift int) int32 {
	switch {
	case shift <= 0:
		return shiftSat(v, -shift)
	case shift < 32:
		return v >> shift
	}
	return 0
}

func sqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz := bits.LeadingZeros32(uint32(x))
	frac := int32(bits.RotateLeft32(uint32(x), lz-24) & 0x7f)
	y := int32(46214)
	if lz&1 == 1 {
		y = 32768
	}
	y >>= lz >> 1
	return y + mulWB(y, 213*frac)
}

func log2lin(x int32) int32 {
	if x < 0 {
		return 0
	}
	out := int32(1) << (x >> 7)
	f := x & 127
	curve := f + mulWB(f*(128-f), -174)
	if x < 2048 {
		return out + out*curve>>7
	}
	return out + out>>7*curve
}

// synthesize turns a frame's symbols and pulses into sound (sections 4.2.7.4 to 4.2.7.9).
func (v *voice) synthesize(x *indices, pulses []int32, out []int16, how int) {
	var gains16 [4]int32
	for k := range v.subframes {
		if k == 0 && how != following {
			v.gainIndex = max(x.gains[0], v.gainIndex-16)
		} else {
			d := x.gains[k] - 4
			if most := 2*36 - 64 + v.gainIndex; d > most {
				v.gainIndex += 2*d - most
			} else {
				v.gainIndex += d
			}
		}
		v.gainIndex = max(0, min(63, v.gainIndex))
		gains16[k] = log2lin(min(mulWB(1907825, int32(v.gainIndex))+2090, 3967))
	}

	lsf := v.book.decode(x.lsf[:])
	var filters [2][16]int32
	filters[1] = lsf.filter(v.order)
	filters[0] = filters[1]
	if v.fresh {
		x.interpolate = 4
	}
	if x.interpolate < 4 {
		var between lsfs
		for i := range v.order {
			between[i] = v.lsf15[i] + int32(x.interpolate)*(lsf[i]-v.lsf15[i])>>2
		}
		filters[0] = between.filter(v.order)
	}
	v.lsf15 = lsf

	var lags [4]int
	var taps14 [4][5]int32
	var scale14 int32
	if x.voiced {
		for k := range v.subframes {
			var off int8
			switch {
			case v.khz == 8 && v.subframes == 4:
				off = lagsNB[k][x.contour]
			case v.khz == 8:
				off = lagsNB10[k][x.contour]
			case v.subframes == 4:
				off = lagsWB[k][x.contour]
			default:
				off = lagsWB10[k][x.contour]
			}
			lags[k] = max(2*v.khz, min(18*v.khz, 2*v.khz+x.lag+int(off)))
			book := [3][][5]int8{ltpGains0, ltpGains1, ltpGains2}[x.period]
			for i, g := range book[x.ltp[k]] {
				taps14[k][i] = int32(g) << 7
			}
		}
		scale14 = [3]int32{15565, 12288, 8192}[x.scale]
	}

	offset := [2][2]int32{{100, 240}, {32, 100}}[x.kind>>1][x.offset] << 4
	var excitation [320]int32
	seed := x.seed
	for i, p := range pulses {
		seed = 907633515 + seed*196314165
		e := p << 14
		if e > 0 {
			e -= 80 << 4
		} else if e < 0 {
			e += 80 << 4
		}
		e += offset
		if seed < 0 {
			e = -e
		}
		excitation[i] = e
		seed += p
	}

	var state [16 + 80]int32
	copy(state[:], v.filter14[:])
	// What the pitch filter reads back: the past without its spectrum, then this frame.
	var residual [320 + 320]int32
	var white [320]int16
	at := v.memory
	for k := range v.subframes {
		filter := &filters[k>>1]
		gain := gains16[k]
		unscale := inverse(gain, 47)
		change := int32(1 << 16)
		if gain != v.gain16 {
			change = divide(v.gain16, gain, 16)
			for i := range 16 {
				state[i] = mulWW(change, state[i])
			}
		}
		v.gain16 = gain
		e := excitation[k*v.sub : (k+1)*v.sub]
		if x.voiced {
			lag := lags[k]
			if k == 0 || k == 2 && x.interpolate < 4 {
				from := v.memory - lag - v.order - 2
				if k == 2 {
					copy(v.past[v.memory:], out[:2*v.sub])
				}
				whiten(white[from:v.memory], v.past[from+k*v.sub:], filter, v.order)
				if k == 0 {
					unscale = mulWB(unscale, scale14) << 2
				}
				for i := 1; i <= lag+2; i++ {
					residual[at-i] = mulWB(unscale, int32(white[v.memory-i]))
				}
			} else if change != 1<<16 {
				for i := 1; i <= lag+2; i++ {
					residual[at-i] = mulWW(change, residual[at-i])
				}
			}
			t := &taps14[k]
			for i := range e {
				p := residual[at-lag-2 : at-lag+3 : at-lag+3]
				sum := 2 + mulWB(p[4], t[0]) + mulWB(p[3], t[1]) + mulWB(p[2], t[2]) + mulWB(p[1], t[3]) + mulWB(p[0], t[4])
				e[i] += sum << 1
				residual[at] = e[i] << 1
				at++
			}
		}
		gain10 := gain >> 6
		half := int32(v.order >> 1)
		o := out[k*v.sub : (k+1)*v.sub]
		for i, w := range e {
			s := state[i : i+17]
			sum := half + mulWB(s[15], filter[0]) + mulWB(s[14], filter[1]) + mulWB(s[13], filter[2]) + mulWB(s[12], filter[3]) +
				mulWB(s[11], filter[4]) + mulWB(s[10], filter[5]) + mulWB(s[9], filter[6]) + mulWB(s[8], filter[7]) +
				mulWB(s[7], filter[8]) + mulWB(s[6], filter[9])
			if v.order == 16 {
				sum += mulWB(s[5], filter[10]) + mulWB(s[4], filter[11]) + mulWB(s[3], filter[12]) +
					mulWB(s[2], filter[13]) + mulWB(s[1], filter[14]) + mulWB(s[0], filter[15])
			}
			s[16] = w + sum<<4
			o[i] = sat16(round(mulWW(s[16], gain10), 8))
		}
		copy(state[:16], state[v.sub:v.sub+16])
	}
	copy(v.filter14[:], state[:16])
	v.fresh = false
}

// whiten takes a filter's shape back out of sound; the first order samples are zero.
func whiten(out, in []int16, filter *[16]int32, order int) {
	clear(out[:order])
	for i := order; i < len(out); i++ {
		var sum int32
		for j, f := range filter[:order] {
			sum += int32(in[i-1-j]) * f
		}
		out[i] = sat16(round(int32(in[i])<<12-sum, 12))
	}
}

// lsfs are line spectral frequencies, which describe a filter and can be interpolated.
type lsfs [16]int32

func (b *lsfBook) decode(x []int) (f lsfs) {
	n := b.order
	var residual [16]int32
	last := int32(0)
	for i := n - 1; i >= 0; i-- {
		entry := b.choose[(x[0]*n+i)/2] >> (i & 1 * 4)
		weight := int32(b.predict[i+int(entry&1)*(n-1)])
		prediction := int32(int16(last)) * weight >> 8
		q := int32(x[1+i]) << 10
		if q > 0 {
			q -= 102
		} else if q < 0 {
			q += 102
		}
		last = prediction + mulWB(q, b.step16)
		residual[i] = last
	}
	for i := range n {
		f[i] = int32(b.first[x[0]*n+i]) << 7
	}
	base := f
	for i := range n {
		below, above := int32(0), int32(1<<15)
		if i > 0 {
			below = base[i-1]
		}
		if i < n-1 {
			above = base[i+1]
		}
		w := min(1<<17/max(base[i]-below, 1)+1<<17/max(above-base[i], 1), 32767)
		f[i] = max(0, min(32767, base[i]+residual[i]<<14/sqrtApprox(w<<16)))
	}
	b.settle(f[:n])
	return f
}

// settle keeps the frequencies in order and a little apart, without which the filter rings.
func (b *lsfBook) settle(f []int32) {
	n := len(f)
	apart := func(i int) int32 { return int32(b.apart[i]) }
	for range 20 {
		worst, at := f[0]-apart(0), 0
		for i := 1; i < n; i++ {
			if d := f[i] - f[i-1] - apart(i); d < worst {
				worst, at = d, i
			}
		}
		if d := 1<<15 - f[n-1] - apart(n); d < worst {
			worst, at = d, n
		}
		if worst >= 0 {
			return
		}
		switch at {
		case 0:
			f[0] = apart(0)
		case n:
			f[n-1] = 1<<15 - apart(n)
		default:
			low, high := int32(0), int32(1<<15)
			for k := range at {
				low += apart(k)
			}
			for k := n; k > at; k-- {
				high -= apart(k)
			}
			low += apart(at) >> 1
			high -= apart(at) >> 1
			mid := round(f[at-1]+f[at], 1)
			if low > high {
				mid = max(high, min(low, mid))
			} else {
				mid = max(low, min(high, mid))
			}
			f[at-1] = mid - apart(at)>>1
			f[at] = f[at-1] + apart(at)
		}
	}
	slices.Sort(f)
	f[0] = max(f[0], apart(0))
	for i := 1; i < n; i++ {
		f[i] = max(f[i], f[i-1]+apart(i))
	}
	f[n-1] = min(f[n-1], 1<<15-apart(n))
	for i := n - 2; i >= 0; i-- {
		f[i] = min(f[i], f[i+1]-apart(i+1))
	}
}

var order16 = [16]int{0, 15, 8, 7, 4, 11, 12, 3, 2, 13, 10, 5, 6, 9, 14, 1}
var order10 = [16]int{0, 9, 6, 3, 4, 5, 8, 1, 2, 7}

// filter turns the frequencies into the coefficients of a stable filter, in Q12.
func (f *lsfs) filter(n int) (out [16]int32) {
	place := &order10
	if n == 16 {
		place = &order16
	}
	var cos [16]int32
	for k := range n {
		i, frac := f[k]>>8, f[k]&255
		cos[place[k]] = round(lsfCos[i]<<8+(lsfCos[i+1]-lsfCos[i])*frac, 4)
	}
	half := n / 2
	poly := func(c []int32) (p [9]int32) {
		p[0], p[1] = 1<<16, -c[0]
		for k := 1; k < half; k++ {
			w := int64(c[2*k])
			p[k+1] = p[k-1]<<1 - round64(w*int64(p[k]), 16)
			for i := k; i > 1; i-- {
				p[i] += p[i-2] - round64(w*int64(p[i-1]), 16)
			}
			p[1] -= int32(w)
		}
		return p
	}
	p, q := poly(cos[:]), poly(cos[1:])
	var a [16]int32
	for k := range half {
		s, d := p[k+1]+p[k], q[k+1]-q[k]
		a[k], a[n-1-k] = -d-s, d-s
	}
	fits := false
	for range 10 {
		var most int32
		at := 0
		for k, v := range a[:n] {
			if v = max(v, -v); v > most {
				most, at = v, k
			}
		}
		most = round(most, 5)
		if most <= 32767 {
			fits = true
			break
		}
		most = min(most, 163838)
		expand(a[:n], 65470-(most-32767)<<14/(most*int32(at+1)>>2))
	}
	for k := range n {
		out[k] = round(a[k], 5)
		if !fits {
			out[k] = int32(sat16(out[k]))
			a[k] = out[k] << 5
		}
	}
	for i := range 16 {
		if stable(out[:n]) {
			break
		}
		expand(a[:n], 65536-2<<i)
		for k := range n {
			out[k] = int32(int16(round(a[k], 5)))
		}
	}
	return out
}

// expand widens a filter's peaks.
func expand(a []int32, chirp int32) {
	less := chirp - 65536
	for i := range a {
		a[i] = mulWW(chirp, a[i])
		chirp += round(chirp*less, 16)
	}
}

// stable tells whether a filter's output dies away, with some margin.
func stable(filter []int32) bool {
	const limit = 16773022 // 0.99975 in Q24
	n := len(filter)
	var a [2][16]int32
	var dc int32
	now := &a[n&1]
	for k, v := range filter {
		dc += v
		now[k] = v << 12
	}
	if dc >= 4096 {
		return false
	}
	gain := int32(1 << 30)
	for k := n - 1; k >= 0; k-- {
		if now[k] > limit || now[k] < -limit {
			return false
		}
		rc := -(now[k] << 7)
		m := 1<<30 - mulMM(rc, rc)
		gain = mulMM(gain, m) << 2
		if k == 0 {
			break
		}
		q := 32 - bits.LeadingZeros32(uint32(max(m, -m)))
		scale := int64(inverse(m, q+30))
		was := now
		now = &a[k&1]
		for i := range k {
			t := was[i] - round64(int64(was[k-i-1])*int64(rc), 31)
			now[i] = round64(int64(t)*scale, q)
		}
	}
	return gain >= 107374
}

// leftRight turns middle and side into left and right, moving to the new predictor over 8 ms.
func (s *silk) leftRight(predictor [2]int32, khz, n int) {
	mid, side := s.work[0][:n+2], s.work[1][:n+2]
	copy(mid, s.stereo.mid[:])
	copy(side, s.stereo.side[:])
	copy(s.stereo.mid[:], mid[n:])
	copy(s.stereo.side[:], side[n:])
	p := s.stereo.predictor
	per := int32(1 << 16 / (8 * khz))
	d0 := round(int32(int16(predictor[0]-p[0]))*int32(int16(per)), 16)
	d1 := round(int32(int16(predictor[1]-p[1]))*int32(int16(per)), 16)
	for i := range n {
		if i < 8*khz {
			p[0] += d0
			p[1] += d1
		} else {
			p = predictor
		}
		sum := (int32(mid[i]) + int32(mid[i+2]) + int32(mid[i+1])<<1) << 9
		sum = int32(side[i+1])<<8 + mulWB(sum, p[0])
		sum += mulWB(int32(mid[i+1])<<11, p[1])
		side[i+1] = sat16(round(sum, 8))
	}
	s.stereo.predictor = predictor
	for i := 1; i <= n; i++ {
		l, r := int32(mid[i])+int32(side[i]), int32(mid[i])-int32(side[i])
		mid[i], side[i] = sat16(l), sat16(r)
	}
}

// resampler is the reference's way to 48 kHz. Any would do, but in frames that use both
// halves of Opus the speech has to line up with the rest to the sample, and this one does.
type resampler struct {
	all    [6]int32
	tail   [8]int16
	waited [16]int16
}

func (r *resampler) run(out []float32, in []int16, khz int) {
	delay := [...]int{8: 0, 12: 4, 16: 7}[khz]
	n := khz - delay
	first := r.waited
	copy(first[delay:khz], in[:n])
	r.batch(out[:48], first[:khz], khz)
	out = out[48:]
	rest := in[n : len(in)-delay]
	for len(rest) > 0 {
		some := min(len(rest), 10*khz)
		r.batch(out[:some*48/khz], rest[:some], khz)
		out, rest = out[some*48/khz:], rest[some:]
	}
	copy(r.waited[:], in[len(in)-delay:])
}

func (r *resampler) batch(out []float32, in []int16, khz int) {
	var twice [8 + 320]int16
	copy(twice[:], r.tail[:])
	s := &r.all
	for k, v := range in {
		x := int32(v) << 10
		twice[8+2*k] = allpass(s[:3], x, 1746, 14986, 39083-65536)
		twice[9+2*k] = allpass(s[3:], x, 6854, 25769, 55542-65536)
	}
	step := [...]int{8: 21846, 12: 32768, 16: 43691}[khz]
	at := 0
	for i := range out {
		f := (at & 0xffff) * 12 >> 16
		b := twice[at>>16:][:8]
		a, z := &resampleFIR[f], &resampleFIR[11-f]
		sum := int32(b[0])*a[0] + int32(b[1])*a[1] + int32(b[2])*a[2] + int32(b[3])*a[3] +
			int32(b[4])*z[3] + int32(b[5])*z[2] + int32(b[6])*z[1] + int32(b[7])*z[0]
		out[i] = float32(sat16(round(sum, 15))) * (1.0 / 32768)
		at += step
	}
	copy(r.tail[:], twice[2*len(in):])
}

func allpass(s []int32, in, a, b, c int32) int16 {
	x := mulWB(in-s[0], a)
	o := s[0] + x
	s[0] = in + x
	x = mulWB(o-s[1], b)
	p := s[1] + x
	s[1] = o + x
	y := p - s[2]
	x = y + mulWB(y, c)
	o = s[2] + x
	s[2] = p + x
	return sat16(round(o, 10))
}
