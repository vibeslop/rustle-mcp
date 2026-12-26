package mpeg4

import (
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

// The kinds of macroblock, as mcbpc has them, and what stands for others.
const (
	inter = iota
	interQ
	fours // four vectors
	intra
	intraQ
	global // moved with the camera
	skipped
)

// macroblock is what is read of one before its coefficients, and what later ones need of it.
type macroblock struct {
	kind     int
	pattern  int // the blocks that have coefficients, the first in bit 5
	qp       int
	packet   int // the first macroblock of the packet it came in, plus 1
	predict  bool
	fields   bool // its transform's rows are of fields
	unsent   bool
	directDC bool // the DC coefficients are coded apart, and
	known    bool // dc has them already
	dc       [6]int32
	sides    [6]side
}

func (m *macroblock) isIntra() bool { return m.kind == intra || m.kind == intraQ }

// side is what the blocks to the right of and below an intra block are predicted from: its
// mean, and its first row and column of coefficients as they were coded.
type side struct {
	dc       int32
	row, col [8]int16
}

var (
	typeCodes   = [2]*mpeg.Codes{mpeg.NewCodes(typesI), mpeg.NewCodes(typesP)}
	lumaCodes   = mpeg.NewCodes(lumas)
	motionCodes = mpeg.NewCodes(motions)
	sizeCodes   = [2]*mpeg.Codes{mpeg.NewCodes(sizesLuma), mpeg.NewCodes(sizesChroma)}
	levelCodes  = [2]*mpeg.Codes{mpeg.NewCodes(levelsIntra), mpeg.NewCodes(levelsInter)}
	// most are the largest level for each last and run, and the longest run for each last and
	// level, which escapes count on from.
	mostLevel [2][2][64]int32
	mostRun   [2][2][64]int
)

func init() {
	for i, list := range []map[string]int16{levelsIntra, levelsInter} {
		for _, v := range list {
			if v == escape {
				continue
			}
			last, run, level := v>>11, int(v>>5&63), int32(v&31)
			mostLevel[i][last][run] = max(mostLevel[i][last][run], level)
			mostRun[i][last][level] = max(mostRun[i][last][level], run)
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// macroblocks decodes a picture's, and returns how many it got through.
func (d *decoder) macroblocks() (int, error) {
	r, l, p := &d.r, d.layer, &d.pic
	total := len(d.mbs)
	qp := p.qp
	d.from = 0
	for at := 0; at < total; {
		end, err := d.packet(at, qp)
		if err != nil {
			return end, err
		}
		if at = end; at >= total {
			break
		}
		if len(r.Data)*8-r.At <= 8 && p.kind == pictureB {
			at = total
		} else if d.dialect == short {
			if r.Peek()>>15 != 1 {
				r.At = (r.At + 7) &^ 7
			}
			r.U(17)
			group := int(r.U(5))
			r.U(2)
			qp = int(r.U(5))
			rows := 1
			if l.height > 400 {
				rows = 2
			}
			at = group * rows * l.wide
		} else {
			marker := d.marker()
			d.stuffing()
			r.U(marker)
			at = int(r.U(bits.Len(uint(total - 1))))
			qp = int(r.U(l.quantBits))
			if r.Flag() { // The header again, for when it was lost.
				for r.Flag() {
				}
				r.U(1)
				r.U(l.bits)
				r.U(1)
				r.U(2 + 3)
				if p.kind == pictureS && l.points > 0 {
					var w warp
					if err := d.readWarp(&w); err != nil {
						return end, err
					}
				}
				if p.kind != pictureI {
					r.U(3)
				}
				if p.kind == pictureB {
					r.U(3)
				}
			}
		}
		if at < end || qp == 0 || r.Over() {
			return end, errPicture
		}
		for ; end < at; end++ {
			// Those the next picture leaves still take no bits in one between. Otherwise a
			// packet was lost.
			if p.kind != pictureB || !d.after.Motion.(*motion).still[end] {
				return end, errPicture
			}
			d.shift(end, &moves{ways: 1})
		}
		d.from = min(at, total-1)
	}
	return total, nil
}

// marker is the length of a resync marker.
func (d *decoder) marker() int {
	switch d.pic.kind {
	case pictureI:
		return 17
	case pictureB:
		return max(18, 16+max(d.pic.reach[0], d.pic.reach[1]))
	}
	return 16 + d.pic.reach[0]
}

// stuffing steps to the next whole byte: a 0, then 1s.
func (d *decoder) stuffing() { d.r.At = d.r.At&^7 + 8 }

// ends is whether a packet stops here: with stuffing and a marker, or with the data.
func (d *decoder) ends() bool {
	r := &d.r
	left := len(r.Data)*8 - r.At
	if d.dialect != full {
		if d.dialect == flash {
			return left < 8 && r.Peek() == 0
		}
		// Zeros, up to a whole byte, and a group's start code.
		if left <= 0 {
			return true
		}
		at := r.At
		defer func() { r.At = at }()
		if r.Peek()>>15 == 1 {
			return true
		}
		if r.At&7 != 0 && r.Peek()>>(24+r.At&7) == 0 {
			r.At = (r.At + 7) &^ 7
			return r.Peek()>>15 == 1
		}
		return false
	}
	n := 8 - r.At&7
	if int(r.Peek()>>(32-n)) != 1<<(n-1)-1 {
		return false
	}
	if left <= n {
		return true
	}
	if !d.layer.marked {
		return false
	}
	at := r.At
	r.At += n
	marker := d.marker()
	found := r.Peek()>>(32-marker) == 1
	r.At = at
	return found
}

// packet decodes macroblocks up to where a marker or the data's end stops them.
func (d *decoder) packet(at, qp int) (int, error) {
	if d.layer.partitioned && d.pic.kind != pictureB {
		return d.parted(at, qp)
	}
	m := d.current.Motion.(*motion)
	for ; at < len(d.mbs); at++ {
		if at > d.from && d.ends() {
			return at, nil
		}
		if at%d.layer.wide == 0 || at == d.from {
			d.pmv = [2][2]vector{}
		}
		mb := &d.mbs[at]
		sides := mb.sides
		*mb = macroblock{qp: qp, packet: d.from + 1, sides: sides}
		var err error
		if d.pic.kind == pictureB {
			err = d.between(at, mb)
		} else {
			m.vectors[at], m.still[at], m.fields[at] = [4]vector{}, false, fieldMotion{}
			err = d.macroblock(at, mb)
		}
		if err != nil {
			return at, err
		}
		if d.r.Over() {
			return at, errPicture
		}
		qp = mb.qp
	}
	return at, nil
}

// readType reads mcbpc.
func (d *decoder) readType(p bool) (kind, chroma int, err error) {
	for {
		v, ok := typeCodes[b2i(p)].Next(&d.r)
		if !ok {
			return 0, 0, errPicture
		}
		if v != 99 {
			return v >> 2, v & 3, nil
		}
	}
}

func turn(qp int, by uint32, most int) int {
	return min(max(qp+[4]int{-1, -2, 1, 2}[by], 1), most)
}

// macroblock reads and rebuilds one of an I, P or S picture.
func (d *decoder) macroblock(at int, mb *macroblock) error {
	r, p, l := &d.r, &d.pic, d.layer
	m := d.current.Motion.(*motion)
	warped := p.kind == pictureS && l.points > 0
	if p.kind != pictureI && r.Flag() {
		return d.unread(at, mb, warped)
	}
	kind, chroma, err := d.readType(p.kind != pictureI)
	if err != nil {
		return err
	}
	if mb.kind = kind; warped && kind < fours && r.Flag() {
		mb.kind = global
	}
	mb.directDC = d.dialect == full && mb.qp < p.limit
	if mb.isIntra() && d.dialect == full {
		mb.predict = r.Flag()
	}
	luma, ok := lumaCodes.Next(r)
	if !ok {
		return errPicture
	}
	if !mb.isIntra() {
		luma ^= 15
	}
	mb.pattern = luma<<2 | chroma
	if kind == interQ || kind == intraQ {
		mb.qp = turn(mb.qp, r.U(2), 1<<l.quantBits-1)
	}
	f := &m.fields[at]
	if l.interlaced {
		if mb.isIntra() || mb.pattern != 0 {
			mb.fields = r.Flag()
		}
		if kind < fours && mb.kind != global {
			if f.on = r.Flag(); f.on {
				f.from = [2]uint8{uint8(r.U(1)), uint8(r.U(1))}
			}
		}
	}
	if err := d.readVectors(at, mb); err != nil {
		return err
	}
	return d.rebuild(at, mb)
}

// unread is a macroblock nothing was sent for.
func (d *decoder) unread(at int, mb *macroblock, warped bool) error {
	mb.kind = skipped
	if warped {
		mb.kind = global
		v := d.average(at)
		d.current.Motion.(*motion).vectors[at] = [4]vector{v, v, v, v}
	} else {
		d.current.Motion.(*motion).still[at] = true
	}
	return d.rebuild(at, mb)
}

// readVectors reads the motion of a macroblock of a P picture.
func (d *decoder) readVectors(at int, mb *macroblock) error {
	m, reach := d.current.Motion.(*motion), d.pic.reach[0]
	to, f := &m.vectors[at], &m.fields[at]
	switch {
	case mb.isIntra():
		return nil
	case mb.kind == global:
		v := d.average(at)
		*to = [4]vector{v, v, v, v}
	case mb.kind == fours:
		for i := range 4 {
			v, err := d.readVector(d.expected(at, i), reach)
			if err != nil {
				return err
			}
			to[i] = v
		}
	case f.on:
		was := d.expected(at, 0)
		was.y /= 2
		for i := range 2 {
			v, err := d.readVector(was, reach)
			if err != nil {
				return err
			}
			f.vectors[i] = v
		}
		a, b := f.vectors[0], f.vectors[1]
		// Down, a field's steps are twice a frame's.
		v := vector{(a.x+b.x)>>1 | (a.x+b.x)&1, a.y + b.y}
		*to = [4]vector{v, v, v, v}
	default:
		v, err := d.readVector(d.expected(at, 0), reach)
		if err != nil {
			return err
		}
		*to = [4]vector{v, v, v, v}
	}
	return nil
}

func (d *decoder) readVector(was vector, reach int) (vector, error) {
	r := &d.r
	for _, to := range [2]*int16{&was.x, &was.y} {
		v, ok := motionCodes.Next(r)
		if !ok {
			return was, errPicture
		}
		if v == 0 {
			continue
		}
		size := max(v, -v)
		if reach > 1 {
			size = (size-1)<<(reach-1) + int(r.U(reach-1)) + 1
		}
		if v < 0 {
			size = -size
		}
		// It wraps around at the end of its range.
		free := 32 - 5 - reach
		*to = int16(int32(int(*to)+size) << free >> free)
	}
	return was, nil
}

// expected is the median of the vectors of three neighbours of block i.
func (d *decoder) expected(at, i int) vector {
	l := d.layer
	x, y := at%l.wide*2+i&1, at/l.wide*2+i>>1
	m := d.current.Motion.(*motion)
	var v [3]vector
	count, one := 0, 0
	for k, place := range [3][2]int{{x - 1, y}, {x, y - 1}, {x + [4]int{2, 1, 1, -1}[i], y - 1}} {
		bx, by := place[0], place[1]
		if bx < 0 || by < 0 || bx >= 2*l.wide {
			continue
		}
		mb := by>>1*l.wide + bx>>1
		if mb < d.from {
			continue
		}
		v[k] = m.vectors[mb][by&1<<1|bx&1]
		count, one = count+1, k
	}
	if count == 1 {
		return v[one]
	}
	return vector{middle(v[0].x, v[1].x, v[2].x), middle(v[0].y, v[1].y, v[2].y)}
}

func middle(a, b, c int16) int16 { return max(min(a, b), min(max(a, b), c)) }

// between reads and rebuilds a macroblock of a B picture.
func (d *decoder) between(at int, mb *macroblock) error {
	r, l, p := &d.r, d.layer, &d.pic
	next := d.after.Motion.(*motion)
	mb.kind = inter
	var move moves
	if next.still[at] {
		move.ways = 1
		d.shift(at, &move)
		return nil
	}
	none := r.Flag()
	direct := none
	ways := 0
	if !none {
		coded := !r.Flag()
		size := 0
		for size < 4 && !r.Flag() {
			size++
		}
		if size == 4 {
			return errPicture
		}
		direct = size == 0
		ways = [4]int{0, 3, 2, 1}[size]
		if coded {
			mb.pattern = int(r.U(6))
		}
		if !direct && mb.pattern != 0 && r.Flag() {
			mb.qp = min(max(mb.qp+4*int(r.U(1))-2, 1), 1<<l.quantBits-1)
		}
		if l.interlaced {
			if mb.pattern != 0 {
				mb.fields = r.Flag()
			}
			if !direct {
				if move.fields = r.Flag(); move.fields {
					for way := range 2 {
						if ways>>way&1 != 0 {
							move.from[way] = [2]uint8{uint8(r.U(1)), uint8(r.U(1))}
						}
					}
				}
			}
		}
	}
	if !direct {
		move.ways = ways
		for way := range 2 {
			if ways>>way&1 == 0 {
				continue
			}
			if !move.fields {
				v, err := d.readVector(d.pmv[way][0], p.reach[way])
				if err != nil {
					return err
				}
				d.pmv[way] = [2]vector{v, v}
				move.vectors[way] = [4]vector{v, v, v, v}
				continue
			}
			for i := range 2 {
				was := d.pmv[way][i]
				was.y /= 2
				v, err := d.readVector(was, p.reach[way])
				if err != nil {
					return err
				}
				move.vectors[way][i] = v
				v.y *= 2
				d.pmv[way][i] = v
			}
		}
	} else {
		var by vector
		if !none {
			var err error
			if by, err = d.readVector(vector{}, 1); err != nil {
				return err
			}
		}
		d.direct(at, next, by, &move)
	}
	d.shift(at, &move)
	return d.differences(at, mb)
}

// direct makes both vectors of a macroblock from the one the next picture has there, by the
// time that lies between (7.6.9.5).
func (d *decoder) direct(at int, next *motion, by vector, move *moves) {
	p := &d.pic
	move.ways = 3
	part := func(v, by int16, since, whole int) (int16, int16) {
		f := int16(int(v)*since/whole) + by
		if by != 0 {
			return f, f - v
		}
		return f, int16(int(v) * (since - whole) / whole)
	}
	if f := &next.fields[at]; f.on {
		move.fields = true
		tick := max(1, d.tick)
		round := func(a int) int { return (a + tick/2) / tick }
		since := 2 * (round(p.time) - round(d.last-p.whole))
		whole := 2 * (round(d.last) - round(d.last-p.whole))
		for i := range 2 {
			late := i - int(f.from[i])
			if !p.topFirst {
				late = -late
			}
			since, whole := since+late, whole+late
			if whole <= 0 {
				since, whole = 1, 2
			}
			move.from[0][i], move.from[1][i] = f.from[i], uint8(i)
			v := f.vectors[i]
			move.vectors[0][i].x, move.vectors[1][i].x = part(v.x, by.x, since, whole)
			move.vectors[0][i].y, move.vectors[1][i].y = part(v.y, by.y, since, whole)
		}
		return
	}
	v := &next.vectors[at]
	move.fours = v[0] != v[1] || v[0] != v[2] || v[0] != v[3]
	// Quarter samples are taken over 16 or 8 at a time, which isn't the same.
	move.fours = move.fours || d.layer.quarter
	for i := range 4 {
		move.vectors[0][i].x, move.vectors[1][i].x = part(v[i].x, by.x, p.since, p.whole)
		move.vectors[0][i].y, move.vectors[1][i].y = part(v[i].y, by.y, p.since, p.whole)
	}
}

// parted reads a packet whose macroblocks' kinds and motion, patterns and coefficients come
// in three parts.
func (d *decoder) parted(first, qp int) (int, error) {
	r, p := &d.r, &d.pic
	m := d.current.Motion.(*motion)
	at := first
	inside := p.kind == pictureI
	warped := p.kind == pictureS && d.layer.points > 0
	for ; ; at++ {
		if inside && r.Peek()>>13 == 0x6b001 || !inside && r.Peek()>>15 == 0x1f001 {
			r.At += 19 - 2*b2i(!inside)
			break
		}
		if at >= len(d.mbs) || r.Over() {
			return first, errPicture
		}
		mb := &d.mbs[at]
		sides := mb.sides
		*mb = macroblock{qp: qp, packet: d.from + 1, sides: sides, known: true, directDC: qp < p.limit}
		m.vectors[at], m.still[at], m.fields[at] = [4]vector{}, false, fieldMotion{}
		if !inside && r.Flag() {
			mb.kind, mb.unsent = skipped, true
			if m.still[at] = !warped; warped {
				mb.kind = global
				v := d.average(at)
				m.vectors[at] = [4]vector{v, v, v, v}
			}
			continue
		}
		kind, chroma, err := d.readType(!inside)
		if err != nil {
			return first, err
		}
		if mb.kind, mb.pattern = kind, chroma; warped && kind < fours && r.Flag() {
			mb.kind = global
		}
		if !inside {
			if err := d.readVectors(at, mb); err != nil {
				return first, err
			}
			mb.predict = kind == interQ || kind == intraQ // Until its change of QP is read.
			continue
		}
		if kind == intraQ {
			qp = turn(qp, r.U(2), 1<<d.layer.quantBits-1)
			mb.qp = qp
		}
		if mb.directDC {
			if err := d.readDCs(mb); err != nil {
				return first, err
			}
		}
	}
	for i := first; i < at; i++ {
		mb := &d.mbs[i]
		if mb.unsent {
			mb.qp = qp
			continue
		}
		turned := mb.predict
		if mb.predict = false; mb.isIntra() {
			mb.predict = r.Flag()
		}
		luma, ok := lumaCodes.Next(r)
		if !ok {
			return first, errPicture
		}
		if !mb.isIntra() {
			luma ^= 15
		}
		mb.pattern |= luma << 2
		if inside {
			continue
		}
		mb.directDC = qp < p.limit
		if turned {
			qp = turn(qp, r.U(2), 1<<d.layer.quantBits-1)
		}
		mb.qp = qp
		if mb.isIntra() && mb.directDC {
			if err := d.readDCs(mb); err != nil {
				return first, err
			}
		}
	}
	for i := first; i < at; i++ {
		if err := d.rebuild(i, &d.mbs[i]); err != nil {
			return i, err
		}
	}
	return at, nil
}

func (d *decoder) readDCs(mb *macroblock) error {
	for b := range 6 {
		v, err := d.readDC(b)
		if err != nil {
			return err
		}
		mb.dc[b] = v
	}
	return nil
}

func (d *decoder) readDC(b int) (int32, error) {
	r := &d.r
	size, ok := sizeCodes[b2i(b > 3)].Next(r)
	if !ok {
		return 0, errPicture
	}
	if size == 0 {
		return 0, nil
	}
	v := int32(r.U(size))
	if v>>(size-1) == 0 {
		v += 1 - 1<<size
	}
	if size > 8 {
		r.U(1)
	}
	return v, nil
}

// rebuild predicts a macroblock and adds its differences.
func (d *decoder) rebuild(at int, mb *macroblock) error {
	if mb.isIntra() {
		for b := range 6 {
			if err := d.inside(at, mb, b); err != nil {
				return err
			}
			to, stride := d.blockAt(at, b, mb.fields)
			mpeg.Put(to, stride, &d.block, false)
		}
		return nil
	}
	if mb.kind == global {
		d.warp(at)
	} else {
		m := d.current.Motion.(*motion)
		f := &m.fields[at]
		move := moves{ways: 1, fours: mb.kind == fours, fields: f.on, vectors: [2][4]vector{m.vectors[at]}}
		if f.on {
			move.vectors[0][0], move.vectors[0][1], move.from[0] = f.vectors[0], f.vectors[1], f.from
		}
		d.shift(at, &move)
	}
	return d.differences(at, mb)
}

// differences reads and adds the blocks of a macroblock that is predicted from others.
func (d *decoder) differences(at int, mb *macroblock) error {
	for b := range 6 {
		if mb.pattern>>(5-b)&1 == 0 {
			continue
		}
		if err := d.outside(mb, b); err != nil {
			d.block = [64]int32{}
			return err
		}
		to, stride := d.blockAt(at, b, mb.fields)
		mpeg.Put(to, stride, &d.block, true)
	}
	return nil
}

// blockAt is where block b of a macroblock lies in the current frame.
func (d *decoder) blockAt(at, b int, fields bool) ([]byte, int) {
	x, y := at%d.layer.wide, at/d.layer.wide
	if b > 3 {
		p := &d.current.Planes[b-3]
		return p.Data[y*8*p.Stride+x*8:], p.Stride
	}
	p := &d.current.Planes[0]
	from := y*16*p.Stride + x*16 + b&1*8
	if fields {
		return p.Data[from+b>>1*p.Stride:], 2 * p.Stride
	}
	return p.Data[from+b>>1*8*p.Stride:], p.Stride
}

// scaleDC is what a mean is multiplied by.
func scaleDC(qp int, chroma bool) int32 {
	switch {
	case qp < 5:
		return 8
	case chroma && qp < 25:
		return int32(qp+13) / 2
	case chroma:
		return int32(qp - 6)
	case qp < 9:
		return int32(2 * qp)
	case qp < 25:
		return int32(qp + 8)
	}
	return int32(2*qp - 16)
}

// next reads a coefficient: the zeros before it and whether it is the last. table is 0 for
// the codes of intra blocks.
func (d *decoder) next(table int) (run int, level int32, last bool, err error) {
	r := &d.r
	v, ok := levelCodes[table].Next(r)
	if !ok {
		return 0, 0, false, errPicture
	}
	if v != escape {
		run, level, last = v>>5&63, int32(v&31), v>>11 != 0
		if r.Flag() {
			level = -level
		}
		return run, level, last, nil
	}
	if d.dialect != full {
		size := 8
		if d.dialect == flash {
			size = 7
			if d.pic.topFirst && r.Flag() {
				size = 11
			}
		}
		last, run = r.Flag(), int(r.U(6))
		level = int32(r.U(size)<<(32-size)) >> (32 - size)
		return run, level, last, nil
	}
	more := r.Flag()
	if more && r.Flag() {
		last, run = r.Flag(), int(r.U(6))
		r.U(1)
		level = int32(r.U(12)<<20) >> 20
		r.U(1)
		return run, level, last, nil
	}
	if v, ok = levelCodes[table].Next(r); !ok || v == escape {
		return 0, 0, false, errPicture
	}
	run, level, last = v>>5&63, int32(v&31), v>>11 != 0
	if more {
		run += mostRun[table][b2i(last)][level] + 1
	} else {
		level += mostLevel[table][b2i(last)][run]
	}
	if r.Flag() {
		level = -level
	}
	return run, level, last, nil
}

// outside reads block b of a macroblock predicted from other frames.
func (d *decoder) outside(mb *macroblock, b int) error {
	c := &d.block
	scan := &scans[0]
	if d.pic.alternate {
		scan = &scans[2]
	}
	qp := int32(mb.qp)
	odd := (qp - 1) | 1
	sum := int32(0)
	for i := 0; ; i++ {
		run, level, last, err := d.next(1)
		if err != nil {
			return err
		}
		if i += run; i > 63 {
			return errPicture
		}
		at := scan[i]
		size := max(level, -level)
		if d.layer.weighted {
			size = min((2*size+1)*int32(d.layer.weights[1][at])*qp>>4, 2047)
		} else {
			size = min(2*size*qp+odd, 2047)
		}
		if level < 0 {
			size = -size
		}
		c[at] = size
		sum += size
		if last {
			break
		}
	}
	if d.layer.weighted && sum&1 == 0 {
		c[63] ^= 1
	}
	return nil
}

// inside reads block b of an intra macroblock, and predicts what it can of its coefficients
// from the blocks around it (7.4.3).
func (d *decoder) inside(at int, mb *macroblock, b int) error {
	c := &d.block
	coded := mb.pattern>>(5-b)&1 != 0
	qp := int32(mb.qp)
	if d.dialect != full {
		dc := int32(d.r.U(8))
		if dc == 255 {
			dc = 128
		}
		odd := (qp - 1) | 1
		for i := 1; coded; i++ {
			run, level, last, err := d.next(1)
			if err != nil {
				return d.drop(err)
			}
			if i += run; i > 63 {
				return d.drop(errPicture)
			}
			size := min(2*max(level, -level)*qp+odd, 2047)
			if level < 0 {
				size = -size
			}
			if level != 0 {
				c[scans[0][i]] = size
			}
			if last {
				break
			}
		}
		c[0] = dc * 8
		return nil
	}
	i := 0
	diff := int32(0)
	if mb.directDC {
		if i = 1; mb.known {
			diff = mb.dc[b]
		} else {
			var err error
			if diff, err = d.readDC(b); err != nil {
				return err
			}
		}
	}
	// The mean is expected to be like the left or the upper block's, whichever side changed
	// less along the corner.
	left, corner, above := d.near(at, b, -1, 0), d.near(at, b, -1, -1), d.near(at, b, 0, -1)
	mean := func(s *side) int32 {
		if s == nil {
			return 1024
		}
		return s.dc
	}
	e, f, g := mean(left), mean(corner), mean(above)
	fromAbove := max(e-f, f-e) < max(f-g, g-f)
	scan := &scans[0]
	if mb.predict {
		scan = &scans[2-b2i(fromAbove)]
	}
	if d.pic.alternate {
		scan = &scans[2]
	}
	for ; coded; i++ {
		run, level, last, err := d.next(0)
		if err != nil {
			return d.drop(err)
		}
		if i += run; i > 63 {
			return d.drop(errPicture)
		}
		c[scan[i]] = level
		if last {
			break
		}
	}
	scale := scaleDC(mb.qp, b > 3)
	was := e
	if fromAbove {
		was = g
	}
	dc := (c[0] + diff + (was+scale/2)/scale) * scale
	dc = min(max(dc, 0), 2047)
	own := &mb.sides[b]
	if mb.predict {
		from, step := left, 8
		if fromAbove {
			from, step = above, 1
		}
		if from != nil {
			list := &from.col
			neighbour := d.nearQP(at, b, fromAbove)
			if fromAbove {
				list = &from.row
			}
			for k := 1; k < 8; k++ {
				v := int32(list[k])
				if neighbour != qp && v != 0 {
					// Rounded to the nearest, halves away from zero.
					v *= neighbour
					if v > 0 {
						v = (v + qp/2) / qp
					} else {
						v = (v - qp/2) / qp
					}
				}
				c[k*step] += v
			}
		}
	}
	for k := 1; k < 8; k++ {
		own.row[k], own.col[k] = int16(c[k]), int16(c[8*k])
	}
	own.dc = dc
	c[0] = dc
	if d.layer.weighted {
		sum := dc
		for k := 1; k < 64; k++ {
			if v := c[k]; v != 0 {
				size := min(max(v, -v)*int32(d.layer.weights[0][k])*qp>>3, 2047)
				if v < 0 {
					size = -size
				}
				c[k] = size
				sum += size
			}
		}
		if sum&1 == 0 {
			c[63] ^= 1
		}
		return nil
	}
	odd := (qp - 1) | 1
	for k := 1; k < 64; k++ {
		if v := c[k]; v != 0 {
			size := min(2*max(v, -v)*qp+odd, 2047)
			if v < 0 {
				size = -size
			}
			c[k] = size
		}
	}
	return nil
}

func (d *decoder) drop(err error) error {
	d.block = [64]int32{}
	return err
}

// neighbour is the macroblock and block beside block b, -1 for none in the packet.
func (d *decoder) neighbour(at, b, dx, dy int) (int, int) {
	x, y := at%d.layer.wide, at/d.layer.wide
	if b > 3 {
		x, y = x+dx, y+dy
	} else {
		bx, by := x*2+b&1+dx, y*2+b>>1+dy
		x, y, b = bx>>1, by>>1, by&1<<1|bx&1
	}
	if x < 0 || y < 0 || y*d.layer.wide+x < d.from {
		return -1, 0
	}
	return y*d.layer.wide + x, b
}

// near is the side of an intra block beside block b, nil when there is none.
func (d *decoder) near(at, b, dx, dy int) *side {
	mb, k := d.neighbour(at, b, dx, dy)
	if mb < 0 || !d.mbs[mb].isIntra() {
		return nil
	}
	return &d.mbs[mb].sides[k]
}

func (d *decoder) nearQP(at, b int, above bool) int32 {
	mb, _ := d.neighbour(at, b, b2i(above)-1, -b2i(above))
	return int32(d.mbs[mb].qp)
}
