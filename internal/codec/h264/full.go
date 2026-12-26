package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec"

// rebuilder decodes the pictures that macroblocks can't.
type rebuilder interface {
	fits(form) bool
	rebuild(*work) error
}

func newFull(f form) rebuilder {
	if f.chroma == 1 && f.depths == [2]int{8, 8} {
		return makeFull[byte](f)
	}
	return makeFull[uint16](f)
}

// full decodes all kinds of pictures: of fields, or of macroblocks that are each of a frame or
// a field (MBAFF); with samples of 8 to 14 bits; with chroma of any size or none; and lossless
// ones.
//
// A macroblock is kept by its place in the frame, whatever the order they come in. A pair, two
// macroblocks one above the other, that is of fields has the top field in the first. The pictures
// of fields are kept as if all of their pairs were.
type full[S sample] struct {
	syntax
	form
	// planes are the picture's, and strides from a row of its frame to the next.
	planes  [3][]S
	strides [3]int
	// chromaWide and chromaHigh are a macroblock's chroma, 0 without any.
	chromaWide, chromaHigh int
	// tools and gray, half of the range, are for luma and chroma.
	tools [2]*tools[S]
	gray  [2]int

	// from has the planes of the slice's references.
	from [2][32][3][]S

	// lined is whether the macroblock is of a field, and pairs whether each pair chooses.
	lined, pairs bool
	// origins are where the macroblock starts in each plane, and steps how far apart its rows are.
	origins, steps [3]int
	// Each 4x4 row's neighbour on the left: its macroblock, that one's place, and its row in it.
	// They are apart where one is of a field and the other isn't.
	lefts            [4]*info
	leftAt, leftRow  [4]int
	aboveAt, rightAt int
	cornerAt         int
	cornerRow        int
	// leftUsable is whether intra prediction can use what is left of either half.
	leftUsable [2]bool

	// qps are what the coefficients of each plane were divided by; plain is that they weren't.
	qps    [3]int
	plain  bool
	coefs  [3 * 256]int32
	quants map[*pps]*quants
	quant  *quants

	edge   [24 * edgeStride]S
	aside  [3][16 * 16]S
	second [16 * 16]S

	slices []*slice
	// next is the macroblock after those decoded so far, by number, if they came in order; -1 if
	// not. smoothed is the bands, rows of macroblocks or of pairs, that were filtered.
	next, smoothed, decoded int
	part                    uint8 // the field, or the whole frame
	last                    bool  // of the picture's fields
}

func makeFull[S sample](f form) *full[S] {
	m := &full[S]{form: f, quants: map[*pps]*quants{}}
	m.infos = make([]info, f.wide*f.high)
	for i, depth := range f.depths {
		m.tools[i], m.gray[i] = toolsOf[S](depth), 1<<(depth-1)
	}
	if f.chroma != 0 {
		m.chromaWide, m.chromaHigh = 16>>one(f.chroma < 3), 16>>one(f.chroma < 2)
	}
	return m
}

func (m *full[S]) fits(f form) bool { return m.form == f }

func planesOf[S sample](p *picture) [3][]S {
	if planes, ok := any(&p.deep).(*[3][]S); ok {
		return *planes
	}
	return *any(&[3][]byte{p.y, p.u, p.v}).(*[3][]S)
}

func (m *full[S]) rebuild(w *work) (err error) {
	for i := range m.infos {
		m.infos[i].slice = 0
	}
	p := w.picture
	m.p, m.slices, m.planes, m.strides = p, w.slices, planesOf[S](p), [3]int{p.strideY, p.strideC, p.strideC}
	pass := func(slices []*slice, part uint8, last bool) {
		m.next, m.smoothed, m.decoded, m.part, m.last = 0, 0, 0, part, last
		m.pairs = p.shown.mixed && part == wholeFrame
		for _, s := range slices {
			if e := m.decode(s); e != nil && err == nil {
				err = e
			}
		}
		m.conceal(w.last)
		bands := m.high
		if m.pairs || part != wholeFrame {
			bands /= 2
		}
		for m.smoothed < bands {
			m.smoothBand()
		}
	}
	if w.turn < 0 {
		pass(w.slices, w.part, p.has == wholeFrame)
	} else {
		pass(w.slices[:w.turn], w.part, false)
		pass(w.slices[w.turn:], w.part^wholeFrame, true)
	}
	if p.has != wholeFrame {
		m.double(p.has)
	}
	return err
}

// size is how large a plane is.
func (m *full[S]) size(plane int) (wide, high int) {
	if plane == 0 {
		return m.wide * 16, m.high * 16
	}
	return m.wide * m.chromaWide, m.high * m.chromaHigh
}

// double fills a frame that has only one field with that field's rows.
func (m *full[S]) double(has uint8) {
	missing := int(2 - has)
	for k, plane := range m.planes {
		wide, high := m.size(k)
		for y := missing; y < high; y += 2 {
			copy(plane[y*m.strides[k]:][:wide], plane[(y^1)*m.strides[k]:][:wide])
		}
	}
	for at := range m.infos {
		if y := at / m.wide; y&1 == missing {
			m.p.lined[at] = true
			m.still(at)
		}
	}
}

// still says that a macroblock moves from nowhere.
func (m *full[S]) still(at int) {
	p := m.p
	p.intra[at] = true
	for l := range 2 {
		clear(p.mv[l][at*16:][:16])
		for k := range 4 {
			p.ref[l][at*4+k], p.who[l][at*4+k] = unused, -1
		}
	}
}

// locate is where the macroblock at a place starts in a plane, and how far apart its rows are.
func (m *full[S]) locate(plane, at int, lined bool) (origin, step int) {
	x, y, stride := at%m.wide, at/m.wide, m.strides[plane]
	wide, high := 16, 16
	if plane > 0 {
		wide, high = m.chromaWide, m.chromaHigh
	}
	if lined {
		return (y&^1*high+y&1)*stride + x*wide, 2 * stride
	}
	return y*high*stride + x*wide, stride
}

// conceal fills the macroblocks that never came with the picture before.
func (m *full[S]) conceal(last *picture) {
	p, lined := m.p, m.part != wholeFrame
	total := len(m.infos)
	if lined {
		total /= 2
	}
	if m.decoded >= total {
		return
	}
	if last != nil && last != p {
		last.Await(codec.Whole)
	}
	for at := range m.infos {
		if m.infos[at].slice != 0 || lined && at/m.wide&1 != int(m.part-topField) {
			continue
		}
		m.still(at)
		if p.lined != nil {
			p.lined[at] = lined
		}
		var from [3][]S
		if last != nil {
			from = planesOf[S](last)
		}
		for k, plane := range m.planes {
			wide, high := 16, 16
			if k > 0 {
				wide, high = m.chromaWide, m.chromaHigh
			}
			origin, step := m.locate(k, at, lined)
			for y := range high {
				to := plane[origin+y*step:][:wide]
				if last == nil {
					fillWith(to, S(m.gray[one(k > 0)]))
				} else {
					copy(to, from[k][origin+y*step:])
				}
			}
		}
	}
}

func (m *full[S]) decode(s *slice) error {
	r := s.data
	m.s, m.r, m.pairs = s, r, s.pairs
	m.quant = m.quants[s.pps]
	if m.quant == nil {
		if len(m.quants) > 32 {
			clear(m.quants)
		}
		m.quant = newQuants(s.pps)
		m.quants[s.pps] = m.quant
	}
	for l := range s.lists {
		for i, p := range s.lists[l][:s.counts[l]] {
			m.from[l][i] = planesOf[S](p)
		}
	}
	m.qp, m.turned = s.qp, false
	if s.cabac {
		m.a.Learn(contexts[s.cabacTable][:], max(s.qp, 0))
		if s.chroma == 3 {
			for k := 1; k < 3; k++ {
				copy(m.a.States[k*contextsOfPlane:], m.a.States[:len(contexts[0])])
			}
		}
		m.a.Restart(r.Data, (r.At+7)>>3)
	}
	total, number := len(m.infos), s.first
	if s.lined() {
		total /= 2
	} else if s.pairs {
		number *= 2
	}
	m.lined = s.lined()
	run := -1
	// chosen is whether the pair said if it is of fields; ahead whether its second macroblock's
	// skip flag, next, was read already.
	chosen, ahead, next := false, false, false
	for ; number < total; number++ {
		second := s.pairs && number&1 != 0
		if s.pairs && !second {
			m.infer(number)
			chosen, ahead = false, false
		}
		m.enter(number)
		if s.kind != sliceI {
			skip := false
			if s.cabac {
				if second && ahead {
					skip = next
				} else {
					skip = m.readSkip()
				}
			} else {
				if run < 0 {
					run = int(r.UE())
				}
				if skip = run > 0; skip {
					run--
				} else {
					run = -1
				}
			}
			if skip {
				if s.pairs && !second {
					// If the other one isn't skipped it says what this one is too.
					if s.cabac {
						m.cur.kind = skipped
						m.enter(number + 1)
						if next, ahead = m.readSkip(), true; !next {
							m.lined, chosen = m.readLined(number), true
						}
						m.cur.slice = 0
						m.enter(number)
					} else if run == 0 && r.More() {
						m.lined, chosen = r.Flag(), true
						m.enter(number)
					}
				}
				m.skip()
				m.follow(number)
				if s.cabac {
					if (!s.pairs || second) && m.a.End() {
						return nil
					}
				} else if run == 0 && !r.More() {
					return nil
				}
				continue
			}
		}
		if s.pairs && !chosen {
			if chosen = true; s.cabac {
				m.lined = m.readLined(number)
			} else {
				m.lined = r.Flag()
			}
			m.enter(number)
		}
		if err := m.macroblock(); err != nil {
			m.cur.slice = 0
			return err
		}
		m.follow(number)
		if s.cabac {
			if (!s.pairs || second) && m.a.End() {
				return nil
			}
			if m.a.Over() {
				return errSlice
			}
		} else {
			if r.Over() {
				return errSlice
			}
			if !r.More() {
				return nil
			}
		}
	}
	return nil
}

// around are the pairs to the left of and above a macroblock's, -1 where they aren't in the slice.
func (m *full[S]) around(number int) (left, above int) {
	x, top := number>>1%m.wide, number>>1/m.wide*2*m.wide
	left, above = -1, -1
	if at := top + x - 1; x > 0 && m.infos[at].slice == m.s.number {
		left = at
	}
	if at := top + x - 2*m.wide; at >= 0 && m.infos[at].slice == m.s.number {
		above = at
	}
	return left, above
}

// infer supposes that a pair is what the ones around it are (7.4.4).
func (m *full[S]) infer(number int) {
	left, above := m.around(number)
	switch {
	case left >= 0:
		m.lined = m.infos[left].lined
	case above >= 0:
		m.lined = m.infos[above].lined
	default:
		m.lined = false
	}
}

func (m *full[S]) readLined(number int) bool {
	left, above := m.around(number)
	return m.a.Bin(70+one(left >= 0 && m.infos[left].lined)+one(above >= 0 && m.infos[above].lined)) != 0
}

// enter moves to a macroblock, by its number, and finds its neighbours (6.4.12).
func (m *full[S]) enter(number int) {
	s, wide := m.s, m.wide
	lower := 0 // which of a pair it is
	switch {
	case s.pairs:
		lower = number & 1
		m.x, m.y = number>>1%wide, number>>1/wide*2+lower
	case m.lined:
		m.x, m.y = number%wide, number/wide*2+int(s.part-topField)
	default:
		m.x, m.y = number%wide, number/wide
	}
	at := m.y*wide + m.x
	m.at = at
	above, corner, right, row := at-wide, at-wide-1, at-wide+1, 3
	left := at - 1
	m.leftAt, m.leftRow, m.slanted = [4]int{left, left, left, left}, [4]int{0, 1, 2, 3}, false
	if s.pairs {
		top := at - lower*wide
		over := top - 2*wide
		// The pair above has two that may touch this one.
		touching := func(pair int) int {
			if pair >= 0 && m.lined && lower == 0 && m.infos[pair].lined {
				return pair
			}
			return pair + wide
		}
		pair := top - 1
		m.slanted = m.x > 0 && m.infos[pair].slice == s.number && m.infos[pair].lined != m.lined
		if m.lined || lower == 0 {
			above, corner, right = touching(over), touching(over-1), touching(over+1)
			if m.y < 2 {
				above, corner, right = -1, -1, -1
			}
		} else {
			above, corner, right = top, pair, -1
			if m.slanted {
				corner, row = pair+wide, 1
			}
		}
		if m.slanted {
			for i := range 4 {
				if m.lined {
					m.leftAt[i], m.leftRow[i] = pair+i>>1*wide, i&1*2
				} else {
					m.leftAt[i], m.leftRow[i] = pair, (i+4*lower)>>1
				}
			}
		}
	} else if m.lined {
		above, corner, right = above-wide, corner-wide, right-wide
	}
	near := func(ok bool, at int) *info {
		if ok && at >= 0 && m.infos[at].slice == s.number {
			return &m.infos[at]
		}
		return &m.nowhere
	}
	for i, at := range m.leftAt {
		m.lefts[i] = near(m.x > 0, at)
	}
	m.aboveAt, m.cornerAt, m.rightAt, m.cornerRow = above, corner, right, row
	m.left, m.above = m.lefts[0], near(true, above)
	m.corner, m.right = near(m.x > 0, corner), near(m.x < wide-1, right)
	half := func(set uint8, i int) uint8 { return set >> (m.leftRow[i]>>1*2 + 1) & 1 }
	m.guessedLeft = half(m.lefts[0].guessed, 0)<<1 | half(m.lefts[2].guessed, 2)<<3
	m.patternLeft = half(m.lefts[0].pattern, 0)<<1 | half(m.lefts[2].pattern, 2)<<3
	m.leftUsable = [2]bool{m.usable(m.lefts[0]), m.usable(m.lefts[2])}
	if m.slanted && !m.lined {
		// Rows alternate between the two.
		both := m.leftUsable[0] && m.usable(&m.infos[m.leftAt[0]+wide])
		m.leftUsable = [2]bool{both, both}
	}
	m.cur = &m.infos[at]
	*m.cur = info{slice: s.number, lined: m.lined}
	if m.p.lined != nil {
		m.p.lined[at] = m.lined
	}
	for k := range m.origins {
		m.origins[k], m.steps[k] = m.locate(k, at, m.lined)
	}
	m.counts = s.counts
	if s.pairs && m.lined {
		m.counts[0], m.counts[1] = 2*s.counts[0], 2*s.counts[1]
	}
}

// follow is called after each macroblock in turn. A band is smoothed once the one below it is
// decoded, which predicts from samples that aren't.
func (m *full[S]) follow(number int) {
	m.decoded++
	if number != m.next {
		m.next = -1
		return
	}
	m.next++
	if size := m.wide << one(m.pairs); m.next%size == 0 && m.next > size {
		m.smoothBand()
	}
}

// setQP is the macroblock's QP, and what the planes make of it (8.5.8).
func (m *full[S]) setQP(qp int) {
	i := m.cur
	i.qp = int8(qp)
	below := [2]int{6 * (m.depths[0] - 8), 6 * (m.depths[1] - 8)}
	m.qps[0] = qp + below[0]
	for k := range 2 {
		v := max(qp+m.s.chromaQP[k], -below[1])
		if v >= 0 {
			v = int(chromaQP(v))
		}
		i.qpc[k], m.qps[k+1] = int8(v), v+below[1]
	}
	m.plain = m.s.lossless && m.qps[0] == 0
}

func (m *full[S]) skip() {
	i := m.cur
	i.kind = skipped
	m.setQP(m.qp)
	m.turned = false
	fillWith(i.modes[:], 2)
	m.p.intra[m.at] = false
	if m.s.kind == sliceB {
		i.guessed = 15
		m.neighbours(0, 1)
		m.guess(15)
		m.keep(2)
		m.compensate(m.move)
		return
	}
	m.neighbours(0, 0)
	m.fill(0, 0, 0, 4, 4, 0, m.skipped())
	m.keep(1)
	m.compensate(m.move)
}

// macroblock reads and rebuilds one that isn't skipped.
func (m *full[S]) macroblock() error {
	kind, intraFrom := 0, [3]int{5, 23, 0}[m.s.kind]
	if m.s.cabac {
		kind = m.readType()
	} else {
		kind = int(m.r.UE())
	}
	if kind > intraFrom+25 {
		return errSlice
	}
	if kind >= intraFrom {
		return m.intra(kind - intraFrom)
	}
	return m.inter(kind)
}

func (m *full[S]) inter(kind int) error {
	i, s := m.cur, m.s
	m.p.intra[m.at] = false
	last := one(s.kind == sliceB)
	m.neighbours(0, last)
	eightsAllowed, err := m.readParts(kind, m.guess)
	if err != nil {
		return err
	}
	m.keep(last + 1)
	m.keepTurns()
	pattern, err := m.readPattern(false)
	if err != nil {
		return err
	}
	i.pattern = uint8(pattern)
	if pattern&15 != 0 && s.transform8x8 && eightsAllowed {
		i.eights = m.readEights()
	}
	if pattern != 0 {
		if err := m.readQP(); err != nil {
			return err
		}
	} else {
		m.turned = false
	}
	m.setQP(m.qp)
	if pattern != 0 {
		if err := m.residuals(); err != nil {
			return err
		}
	}
	m.compensate(m.move)
	for k := range m.lumas() {
		m.addLuma(k, inter)
	}
	m.addChroma(inter)
	return nil
}

// lumas is how many planes are coded as luma is: all in 4:4:4.
func (m *full[S]) lumas() int { return 1 + 2*one(m.chroma == 3) }

func (m *full[S]) intra(kind int) error {
	i := m.cur
	m.still(m.at)
	fillWith(i.modes[:], 2)
	if kind == 25 {
		return m.raw()
	}
	pattern := 0
	if kind == 0 {
		i.kind = intra4
		if m.s.transform8x8 && m.readEights() {
			i.kind, i.eights = intra8, true
		}
		m.readModes(m.modesAround())
	} else {
		i.kind = intra16
		pattern = (kind - 1) / 12 * 15
		if m.chroma%3 != 0 {
			pattern |= (kind - 1) / 4 % 3 << 4
		}
	}
	mode := 0
	if m.chroma%3 != 0 {
		var err error
		if mode, err = m.readChromaMode(); err != nil {
			return err
		}
	}
	i.chroma = uint8(mode)
	if kind == 0 {
		var err error
		if pattern, err = m.readPattern(true); err != nil {
			return err
		}
	}
	i.pattern = uint8(pattern)
	if pattern != 0 || kind != 0 {
		if err := m.readQP(); err != nil {
			return err
		}
	} else {
		m.turned = false
	}
	m.setQP(m.qp)
	if err := m.residuals(); err != nil {
		return err
	}
	for k := range m.lumas() {
		if kind != 0 {
			at, step := m.origins[k], m.steps[k]
			mode := (kind - 1) % 4
			flatten(m.planes[k], at, step, 16, 16, mode, m.gray[one(k > 0)], m.leftUsable[0] && m.leftUsable[1], m.usable(m.above))
			m.addLuma(k, mode)
		} else {
			m.rebuildSmall(k)
		}
	}
	if m.chroma%3 != 0 {
		m.predictChroma(mode)
		m.addChroma([4]int{inter, 1, 0, inter}[mode])
	}
	return nil
}

func (m *full[S]) modesAround() (left, above [4]int8) {
	left, above = [4]int8{-1, -1, -1, -1}, [4]int8{-1, -1, -1, -1}
	for y := range left {
		if m.usable(m.lefts[y]) {
			left[y] = m.lefts[y].modes[m.leftRow[y]*4+3]
		}
	}
	if m.usable(m.above) {
		above = [4]int8(m.above.modes[12:])
	}
	return left, above
}

// raw reads a macroblock stored as plain samples.
func (m *full[S]) raw() error {
	i := m.cur
	i.kind, i.pattern, i.dc = pcm, 47, 7
	m.setQP(0)
	m.turned = false
	fillWith(i.counts[:], 16)
	at := 0
	if m.s.cabac {
		at = m.a.Raw()
	} else {
		at = (m.r.At + 7) >> 3
	}
	size := (256*m.depths[0] + 2*m.chromaWide*m.chromaHigh*m.depths[1]) / 8
	if at < 0 || at+size > len(m.r.Data) {
		return errSlice
	}
	r := newReader(m.r.Data)
	r.At = at * 8
	for k, plane := range m.planes {
		wide, high := 16, 16
		if k > 0 {
			wide, high = m.chromaWide, m.chromaHigh
		}
		for y := range high {
			row := plane[m.origins[k]+y*m.steps[k]:][:wide]
			for x := range row {
				row[x] = S(r.U(m.depths[one(k > 0)]))
			}
		}
	}
	if m.s.cabac {
		m.a.Restart(m.r.Data, at+size)
	} else {
		m.r.At = (at + size) * 8
	}
	return nil
}
