package h264

// What a macroblock is made of.
const (
	intra4 = iota + 1
	intra8
	intra16
	pcm
	inter
	skipped // P_Skip, B_Skip
	direct  // B_Direct_16x16
)

// info is what later macroblocks and the deblocking filter need to know of one.
type info struct {
	slice  int32
	kind   uint8
	qp     int8
	qpc    [2]int8
	eights bool // 8x8 transform
	whole  bool // moves as one
	lined  bool // of one field
	// pattern is the coded block pattern: 4 bits of luma, then chroma's 0 to 2.
	pattern uint8
	chroma  uint8 // prediction mode
	// dc has a bit for each plane whose DC block has coefficients.
	dc uint8
	// guessed has a bit for each 8x8 block whose motion was derived, not coded.
	guessed uint8
	// counts are the coefficients of each 4x4 block, by row: 16 of luma, 4 of U, 4 of V. In a
	// rebuilder each plane has 16.
	counts [48]uint8
	modes  [16]int8
	// turns are the sizes of the coded vector differences.
	turns [2][16][2]uint8
}

func (i *info) isIntra() bool { return i.kind-intra4 <= pcm-intra4 }

// The caches hold a macroblock's 4x4 blocks with a border of its neighbours': a row above
// and a column on each side, cacheWide to a row.
const (
	cacheWide  = 6
	cacheStart = cacheWide + 1
)

const (
	unknown = -2 // not decoded, or in another slice
	unused  = -1
)

// syntax reads a slice's macroblocks: what all kinds of video have in common.
type syntax struct {
	infos   []info
	nowhere info

	s   *slice
	p   *picture
	r   *reader
	a   arithmetic
	at  int // the macroblock's place, by row
	x   int
	y   int
	cur *info
	// left and above are never nil; unavailable ones are &nowhere, of slice 0.
	left, above, corner, right *info
	// guessedLeft is guessed of the macroblock on the left, as far as this one touches it.
	guessedLeft uint8
	// patternLeft is the luma of its pattern, likewise.
	patternLeft uint8
	qp          int
	turned      bool // the last macroblock changed the QP
	// counts are how many references each list has for this macroblock.
	counts [2]int

	refs  [2][5 * cacheWide]int8
	mvs   [2][5 * cacheWide]motion
	turns [2][5 * cacheWide][2]uint8
	// slanted is whether the blocks to the upper left aren't in the caches' first column, but
	// in these, because the macroblocks there are fields and this isn't, or the reverse.
	slanted  bool
	upperRef [2][4]int8
	upperMV  [2][4]motion
}

// macroblocks decodes a picture's macroblocks: those of nearly all video, whole frames of 8 bits
// in 4:2:0. A rebuilder takes the others.
type macroblocks struct {
	syntax
	wide, high int

	coefs  [24 * 16]int16
	quants map[*pps]*quant
	quant  *quant

	edge    [24 * edgeStride]byte
	aside   [16 * 24]byte
	tools   *tools[byte]
	second  [16 * 16]byte
	decoded int

	slices []*slice
	// next is the macroblock after those decoded so far, if they are in order from the
	// first; -1 if they aren't. smoothed is the rows that went through the deblocking filter.
	next, smoothed int
}

func newMacroblocks(wide, high int) *macroblocks {
	return &macroblocks{tools: toolsOf[byte](8), wide: wide, high: high, syntax: syntax{infos: make([]info, wide*high)}, quants: map[*pps]*quant{}}
}

func (m *macroblocks) begin(p *picture, slices []*slice) {
	for i := range m.infos {
		m.infos[i].slice = 0
	}
	m.p, m.slices, m.decoded, m.next, m.smoothed = p, slices, 0, 0, 0
}

// follow is called after each macroblock in turn. A row is smoothed once the one below it is
// decoded, which predicts from samples that aren't.
func (m *macroblocks) follow() {
	m.decoded++
	if m.at != m.next {
		m.next = -1
		return
	}
	if m.next++; m.x == m.wide-1 && m.y > 0 {
		m.smoothRow()
		// The next row's edge changes the last three.
		m.p.Reach(m.y*16 - 4)
	}
}

// zOrder is a 4x4 block's place by row, by its number in decoding order; blockAt is the
// reverse.
var zOrder = [16]uint8{0, 1, 4, 5, 2, 3, 6, 7, 8, 9, 12, 13, 10, 11, 14, 15}
var blockAt = [16]uint8{0, 1, 4, 5, 2, 3, 6, 7, 8, 9, 12, 13, 10, 11, 14, 15}

func (m *macroblocks) decode(s *slice) error {
	r := s.data
	m.s, m.r = s, r
	m.quant = m.quants[s.pps]
	if m.quant == nil {
		if len(m.quants) > 32 {
			clear(m.quants)
		}
		m.quant = newQuant(s.pps)
		m.quants[s.pps] = m.quant
	}
	m.qp, m.turned, m.counts = s.qp, false, s.counts
	if s.cabac {
		m.a.Learn(contexts[s.cabacTable][:460], s.qp)
		m.a.Restart(r.Data, (r.At+7)>>3)
	}
	run := -1
	for m.at = s.first; m.at < len(m.infos); m.at++ {
		m.enter()
		if s.kind != sliceI {
			skip := false
			if s.cabac {
				skip = m.readSkip()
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
				m.skip()
				if s.cabac {
					if m.a.End() {
						m.follow()
						return nil
					}
				} else if run == 0 && !r.More() {
					m.follow()
					return nil
				}
				m.follow()
				continue
			}
		}
		if err := m.macroblock(); err != nil {
			m.cur.slice = 0
			return err
		}
		m.follow()
		if s.cabac {
			if m.a.End() {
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

// enter moves to macroblock m.at.
func (m *macroblocks) enter() {
	m.x, m.y = m.at%m.wide, m.at/m.wide
	near := func(ok bool, at int) *info {
		if ok && m.infos[at].slice == m.s.number {
			return &m.infos[at]
		}
		return &m.nowhere
	}
	m.left = near(m.x > 0, m.at-1)
	m.above = near(m.y > 0, m.at-m.wide)
	m.corner = near(m.x > 0 && m.y > 0, m.at-m.wide-1)
	m.right = near(m.x < m.wide-1 && m.y > 0, m.at-m.wide+1)
	m.guessedLeft, m.patternLeft = m.left.guessed, m.left.pattern
	m.cur = &m.infos[m.at]
	*m.cur = info{slice: m.s.number}
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (m *syntax) readSkip() bool {
	at := 11
	if m.s.kind == sliceB {
		at = 24
	}
	coded := func(i *info) int { return one(i.slice != 0 && i.kind != skipped) }
	return m.a.Bin(at+coded(m.left)+coded(m.above)) != 0
}

// setQP is the macroblock's QP, and what chroma makes of it.
func (m *macroblocks) setQP(i *info, qp int) {
	i.qp = int8(qp)
	i.qpc = [2]int8{chromaQP(qp + m.s.chromaQP[0]), chromaQP(qp + m.s.chromaQP[1])}
}

func chromaQP(qp int) int8 {
	qp = min(max(qp, 0), 51)
	if qp < 30 {
		return int8(qp)
	}
	return [22]int8{29, 30, 31, 32, 32, 33, 34, 34, 35, 35, 36, 36, 37, 37, 37, 38, 38, 38, 39, 39, 39, 39}[qp-30]
}

func (m *macroblocks) skip() {
	i := m.cur
	i.kind = skipped
	m.setQP(i, m.qp)
	m.turned = false
	for k := range i.modes {
		i.modes[k] = 2
	}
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

// skipped is how a skipped macroblock of a P slice moves (8.4.1.1).
func (m *syntax) skipped() motion {
	a, b := cacheStart-1, cacheStart-cacheWide
	refs, mvs := &m.refs[0], &m.mvs[0]
	still := func(k int) bool { return refs[k] == unknown || refs[k] == 0 && mvs[k] == motion{} }
	if still(a) || still(b) {
		return motion{}
	}
	return m.predict(0, 0, 0, 4, 0)
}

// neighbours loads the caches' borders for lists first to last.
func (m *macroblocks) neighbours(first, last int) {
	p := m.p
	for l := first; l <= last; l++ {
		refs, mvs := &m.refs[l], &m.mvs[l]
		if m.corner.slice != 0 {
			at := m.at - m.wide - 1
			refs[0], mvs[0] = p.ref[l][at*4+3], p.mv[l][at*16+15]
		} else {
			refs[0], mvs[0] = unknown, motion{}
		}
		if m.above.slice != 0 {
			at := m.at - m.wide
			from := p.mv[l][at*16+12:][:4]
			r0, r1 := p.ref[l][at*4+2], p.ref[l][at*4+3]
			refs[1], refs[2], refs[3], refs[4] = r0, r0, r1, r1
			copy(mvs[1:5], from)
		} else {
			for k := 1; k < 5; k++ {
				refs[k], mvs[k] = unknown, motion{}
			}
		}
		if m.right.slice != 0 {
			at := m.at - m.wide + 1
			refs[5], mvs[5] = p.ref[l][at*4+2], p.mv[l][at*16+12]
		} else {
			refs[5], mvs[5] = unknown, motion{}
		}
		for y := range 4 {
			k := cacheStart - 1 + y*cacheWide
			if m.left.slice != 0 {
				at := m.at - 1
				refs[k], mvs[k] = p.ref[l][at*4+1+y/2*2], p.mv[l][at*16+y*4+3]
			} else {
				refs[k], mvs[k] = unknown, motion{}
			}
		}
		if m.s.cabac {
			turns := &m.turns[l]
			copy(turns[1:5], m.above.turns[l][12:])
			for y := range 4 {
				turns[cacheStart-1+y*cacheWide] = m.left.turns[l][y*4+3]
			}
		}
	}
}

// predict is the vector expected of a block w wide at (x, y), in 4x4 blocks, whose
// reference is ref (8.4.1.3).
func (m *syntax) predict(l, x, y, w int, ref int8) motion {
	refs, mvs := &m.refs[l], &m.mvs[l]
	at := cacheStart + y*cacheWide + x
	a, b := at-1, at-cacheWide
	c := b + w
	refC := refs[c]
	if y > 0 && (x+w > 3 || blockAt[(y-1)*4+x+w] > blockAt[y*4+x]) {
		refC = unknown
	}
	mvC := mvs[c]
	if refC == unknown {
		refC, mvC = refs[b-1], mvs[b-1]
		if m.slanted && x == 0 && y > 0 {
			refC, mvC = m.upperRef[l][y], m.upperMV[l][y]
		}
	}
	refA, refB := refs[a], refs[b]
	matches := one(refA == ref) + one(refB == ref) + one(refC == ref)
	if matches == 1 {
		switch ref {
		case refA:
			return mvs[a]
		case refB:
			return mvs[b]
		}
		return mvC
	}
	if matches == 0 && refB == unknown && refC == unknown && refA != unknown {
		return mvs[a]
	}
	return motion{middle(mvs[a].x, mvs[b].x, mvC.x), middle(mvs[a].y, mvs[b].y, mvC.y)}
}

func middle(a, b, c int16) int16 { return max(min(a, b), min(max(a, b), c)) }

// fill sets the motion of a block.
func (m *syntax) fill(l, x, y, w, h int, ref int8, v motion) {
	for at := cacheStart + y*cacheWide + x; h > 0; h, at = h-1, at+cacheWide {
		for k := at; k < at+w; k++ {
			m.refs[l][k], m.mvs[l][k] = ref, v
		}
	}
}

func (m *syntax) fillRefs(l, x, y, w, h int, ref int8) {
	for at := cacheStart + y*cacheWide + x; h > 0; h, at = h-1, at+cacheWide {
		for k := at; k < at+w; k++ {
			m.refs[l][k] = ref
		}
	}
}

// keep stores the caches' motion with the picture, for the given number of lists.
func (m *macroblocks) keep(lists int) {
	for l := range 2 {
		refs, whos := m.p.ref[l][m.at*4:][:4], m.p.who[l][m.at*4:][:4]
		if l >= lists {
			for k := range 4 {
				refs[k], whos[k] = unused, -1
			}
			clear(m.p.mv[l][m.at*16:][:16])
			continue
		}
		for k := range 4 {
			ref := m.refs[l][cacheStart+(k>>1)*2*cacheWide+(k&1)*2]
			refs[k], whos[k] = ref, -1
			if ref >= 0 {
				whos[k] = m.s.lists[l][ref&31].id
			}
		}
		to := m.p.mv[l][m.at*16:][:16]
		for y := range 4 {
			copy(to[y*4:y*4+4], m.mvs[l][cacheStart+y*cacheWide:][:4])
		}
	}
}

// macroblock reads and rebuilds one that isn't skipped.
func (m *macroblocks) macroblock() error {
	kind := 0
	intraFrom := 0
	switch m.s.kind {
	case sliceP:
		intraFrom = 5
	case sliceB:
		intraFrom = 23
	}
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

// readType is mb_type, with CABAC.
func (m *syntax) readType() int {
	a := &m.a
	switch m.s.kind {
	case sliceP:
		if a.Bin(14) == 0 {
			if a.Bin(15) == 0 {
				return 3 * int(a.Bin(16))
			}
			return 2 - int(a.Bin(17))
		}
		return 5 + m.readIntraType(17, false)
	case sliceB:
		coded := func(i *info) int { return one(i.slice != 0 && i.kind != skipped && i.kind != direct) }
		if a.Bin(27+coded(m.left)+coded(m.above)) == 0 {
			return 0
		}
		if a.Bin(30) == 0 {
			return 1 + int(a.Bin(32))
		}
		v := a.Bin(31) << 3
		v |= a.Bin(32) << 2
		v |= a.Bin(32) << 1
		v |= a.Bin(32)
		switch {
		case v < 8:
			return int(v) + 3
		case v == 13:
			return 23 + m.readIntraType(32, false)
		case v == 14:
			return 11
		case v == 15:
			return 22
		}
		return int(v<<1|a.Bin(32)) - 4
	}
	return m.readIntraType(3, true)
}

func (m *syntax) readIntraType(base int, slice bool) int {
	a := &m.a
	if slice {
		big := func(i *info) int { return one(i.slice != 0 && i.kind != intra4 && i.kind != intra8) }
		if a.Bin(base+big(m.left)+big(m.above)) == 0 {
			return 0
		}
		base += 2
	} else if a.Bin(base) == 0 {
		return 0
	}
	if a.End() {
		return 25
	}
	more := one(slice)
	kind := 1 + 12*int(a.Bin(base+1))
	if a.Bin(base+2) != 0 {
		kind += 4 + 4*int(a.Bin(base+2+more))
	}
	kind += 2 * int(a.Bin(base+3+more))
	return kind + int(a.Bin(base+3+2*more))
}

func (m *syntax) readPattern(intra bool) (int, error) {
	if !m.s.cabac {
		v := m.r.UE()
		if v > 47 || v > 15 && m.s.chroma%3 == 0 {
			return 0, errSlice
		}
		if m.s.chroma%3 == 0 {
			return int(fewPatterns[one(!intra)][v]), nil
		}
		return int(patterns[one(!intra)][v]), nil
	}
	a := &m.a
	// off is whether a neighbour's 8x8 block is without coefficients.
	left, above := int(m.patternLeft), int(m.above.pattern)
	if m.left.slice == 0 {
		left = 15
	}
	if m.above.slice == 0 {
		above = 15
	}
	v := int(a.Bin(73 + one(left&2 == 0) + 2*one(above&4 == 0)))
	v |= int(a.Bin(73+one(v&1 == 0)+2*one(above&8 == 0))) << 1
	v |= int(a.Bin(73+one(left&8 == 0)+2*one(v&1 == 0))) << 2
	v |= int(a.Bin(73+one(v&4 == 0)+2*one(v&2 == 0))) << 3
	if m.s.chroma%3 == 0 {
		return v, nil
	}
	left = int(m.left.pattern)
	if a.Bin(77+one(left>>4 != 0)+2*one(above>>4 != 0)) != 0 {
		v += 16 << a.Bin(81+one(left>>4 == 2)+2*one(above>>4 == 2))
	}
	return v, nil
}

func (m *syntax) readEights() bool {
	if m.s.cabac {
		return m.a.Bin(399+one(m.left.eights)+one(m.above.eights)) != 0
	}
	return m.r.Flag()
}

// readQP is mb_qp_delta, applied.
func (m *syntax) readQP() error {
	delta := 0
	if m.s.cabac {
		if m.a.Bin(60+one(m.turned)) != 0 {
			v, context := 1, 62
			for m.a.Bin(context) != 0 {
				context = 63
				if v++; v > 104 {
					return errSlice
				}
			}
			if delta = (v + 1) >> 1; v&1 == 0 {
				delta = -delta
			}
		}
	} else {
		delta = int(m.r.SE())
	}
	m.turned = delta != 0
	// Deeper samples have QPs below 0.
	below := 6 * (m.s.depths[0] - 8)
	if delta < -26-below/2 || delta > 25+below/2 {
		return errSlice
	}
	m.qp = (m.qp+delta+52+2*below)%(52+below) - below
	return nil
}

// intra reads and rebuilds an intra macroblock.
func (m *macroblocks) intra(kind int) error {
	i := m.cur
	m.p.intra[m.at] = true
	for l := range 2 {
		clear(m.p.mv[l][m.at*16:][:16])
		for k := range 4 {
			m.p.ref[l][m.at*4+k], m.p.who[l][m.at*4+k] = unused, -1
		}
	}
	for k := range i.modes {
		i.modes[k] = 2
	}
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
		pattern = (kind-1)/12*15 | (kind-1)/4%3<<4
	}
	mode, err := m.readChromaMode()
	if err != nil {
		return err
	}
	i.chroma = uint8(mode)
	if kind == 0 {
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
	m.setQP(i, m.qp)
	if err := m.residuals(); err != nil {
		return err
	}
	if kind != 0 {
		m.rebuild16((kind - 1) % 4)
	} else {
		m.rebuildSmall()
	}
	m.predictChroma(mode)
	m.addChroma()
	return nil
}

// readChromaMode is intra_chroma_pred_mode.
func (m *syntax) readChromaMode() (mode int, err error) {
	if m.s.cabac {
		other := func(i *info) int { return one(i.chroma != 0) }
		if m.a.Bin(64+other(m.left)+other(m.above)) != 0 {
			for mode = 1; mode < 3 && m.a.Bin(67) != 0; mode++ {
			}
		}
		return mode, nil
	}
	if mode = int(m.r.UE()); mode > 3 {
		return 0, errSlice
	}
	return mode, nil
}

// modesAround are the modes of the blocks to the left and above, -1 where there are none to use.
func (m *macroblocks) modesAround() (left, above [4]int8) {
	left, above = [4]int8{-1, -1, -1, -1}, [4]int8{-1, -1, -1, -1}
	if m.usable(m.left) {
		for y := range left {
			left[y] = m.left.modes[y*4+3]
		}
	}
	if m.usable(m.above) {
		above = [4]int8(m.above.modes[12:])
	}
	return left, above
}

// readModes reads how each block of an intra macroblock is predicted (8.3.1.1).
func (m *syntax) readModes(lefts, aboves [4]int8) {
	i := m.cur
	step := 1
	if i.kind == intra8 {
		step = 4
	}
	for b := 0; b < 16; b += step {
		at := int(zOrder[b])
		x, y := at&3, at>>2
		left, above := lefts[y], aboves[x]
		if x > 0 {
			left = i.modes[at-1]
		}
		if y > 0 {
			above = i.modes[at-4]
		}
		mode := min(left, above)
		if mode < 0 {
			mode = 2
		}
		if m.s.cabac {
			if m.a.Bin(68) == 0 {
				rest := int8(m.a.Bin(69))
				rest |= int8(m.a.Bin(69)) << 1
				rest |= int8(m.a.Bin(69)) << 2
				if rest >= mode {
					rest++
				}
				mode = rest
			}
		} else if !m.r.Flag() {
			rest := int8(m.r.U(3))
			if rest >= mode {
				rest++
			}
			mode = rest
		}
		i.modes[at] = mode
		if step == 4 {
			i.modes[at+1], i.modes[at+4], i.modes[at+5] = mode, mode, mode
		}
	}
}

// raw reads a macroblock stored as plain samples.
func (m *macroblocks) raw() error {
	i := m.cur
	i.kind, i.pattern, i.dc = pcm, 47, 7
	i.qp, i.qpc = 0, [2]int8{chromaQP(m.s.chromaQP[0]), chromaQP(m.s.chromaQP[1])}
	m.turned = false
	for k := range i.counts {
		i.counts[k] = 16
	}
	at := 0
	if m.s.cabac {
		at = m.a.Raw()
	} else {
		at = (m.r.At + 7) >> 3
	}
	if at < 0 || at+384 > len(m.r.Data) {
		return errSlice
	}
	from := m.r.Data[at : at+384]
	p := m.p
	for y := range 16 {
		copy(p.y[(m.y*16+y)*p.strideY+m.x*16:][:16], from[y*16:])
	}
	for y := range 8 {
		copy(p.u[(m.y*8+y)*p.strideC+m.x*8:][:8], from[256+y*8:])
		copy(p.v[(m.y*8+y)*p.strideC+m.x*8:][:8], from[320+y*8:])
	}
	if m.s.cabac {
		m.a.Restart(m.r.Data, at+384)
	} else {
		m.r.At = (at + 384) * 8
	}
	return nil
}

// near is the count of coefficients around a 4x4 block of luma or chroma, for CAVLC.
func (m *macroblocks) near(plane, x, y int) int {
	i := m.cur
	first, wide, last := 0, 4, 3
	if plane > 0 {
		first, wide, last = 12+plane*4, 2, 1
	}
	at := first + y*wide + x
	a, b := -1, -1
	if x > 0 {
		a = int(i.counts[at-1])
	} else if m.left.slice != 0 {
		a = int(m.left.counts[at+last])
	}
	if y > 0 {
		b = int(i.counts[at-wide])
	} else if m.above.slice != 0 {
		b = int(m.above.counts[at+last*wide])
	}
	switch {
	case a < 0 && b < 0:
		return 0
	case a < 0:
		return b
	case b < 0:
		return a
	}
	return (a + b + 1) >> 1
}

// coded reads coded_block_flag for a block: whether it has any coefficients.
func (m *macroblocks) coded(kind, plane, x, y int) bool {
	i := m.cur
	outside := one(i.isIntra())
	a, b := outside, outside
	if kind == lumaDC || kind == chromaDC {
		if m.left.slice != 0 {
			a = int(m.left.dc >> plane & 1)
		}
		if m.above.slice != 0 {
			b = int(m.above.dc >> plane & 1)
		}
		return m.a.Bin(codedAt[kind]+a+2*b) != 0
	}
	first, wide, last := 0, 4, 3
	if plane > 0 {
		first, wide, last = 12+plane*4, 2, 1
	}
	at := first + y*wide + x
	if x > 0 {
		a = one(i.counts[at-1] != 0)
	} else if m.left.slice != 0 {
		a = one(m.left.counts[at+last] != 0)
	}
	if y > 0 {
		b = one(i.counts[at-wide] != 0)
	} else if m.above.slice != 0 {
		b = one(m.above.counts[at+last*wide] != 0)
	}
	return m.a.Bin(codedAt[kind]+a+2*b) != 0
}

// block reads one block of coefficients.
func (m *macroblocks) block(to []int16, kind, plane, x, y, count int, scan []uint8, by []int32) (int, error) {
	if m.s.cabac {
		if !m.coded(kind, plane, x, y) {
			return 0, nil
		}
		return readMap(&m.a, to, kind, count, scan, by), nil
	}
	near := 0
	if kind != chromaDC {
		if kind == lumaDC {
			plane = 0
		}
		near = m.near(plane, x, y)
	}
	n := readRuns(m.r, to, kind, near, count, scan, by)
	if n < 0 {
		return 0, errSlice
	}
	return n, nil
}

var ascending = [16]uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}

// residuals reads the macroblock's coefficients into coefs, dequantized. Those of a 4x4
// block are 16 in a row in decoding order; an 8x8 block takes the place of four.
func (m *macroblocks) residuals() error {
	i := m.cur
	pattern := int(i.pattern)
	set := 0
	if !i.isIntra() {
		set = 3
	}
	by := m.quant.four[set][i.qp][:]
	kind, scan, from, count := luma4, zigzag4[:], by, 16
	if i.kind == intra16 {
		var dc [16]int16
		n, err := m.block(dc[:], lumaDC, 0, 0, 0, 16, zigzag4[:], nil)
		if err != nil {
			return err
		}
		if n > 0 {
			i.dc |= 1
			spreadLuma(m.coefs[:], &dc, by[0]>>2)
		}
		kind, scan, from, count = lumaAC, zigzag4[1:], by[1:], 15
	}
	for b8 := range 4 {
		if pattern>>b8&1 == 0 {
			continue
		}
		if i.eights {
			by := m.quant.eight[set/3][i.qp][:]
			to := m.coefs[b8*64:][:64]
			at := int(zOrder[b8*4])
			if m.s.cabac {
				n := uint8(readMap(&m.a, to, luma8, 64, zigzag8[:], by))
				i.counts[at], i.counts[at+1], i.counts[at+4], i.counts[at+5] = n, n, n, n
				continue
			}
			for k := range 4 {
				at := int(zOrder[b8*4+k])
				n := readRuns(m.r, to, luma4, m.near(0, at&3, at>>2), 16, fourOfEight[k][:], m.quant.parted[set/3][i.qp][k][:])
				if n < 0 {
					return errSlice
				}
				i.counts[at] = uint8(n)
			}
			continue
		}
		for b := b8 * 4; b < b8*4+4; b++ {
			at := int(zOrder[b])
			n, err := m.block(m.coefs[b*16:][:16], kind, 0, at&3, at>>2, count, scan, from)
			if err != nil {
				return err
			}
			i.counts[at] = uint8(n)
		}
	}
	if pattern>>4 == 0 {
		return nil
	}
	for plane := 1; plane < 3; plane++ {
		by := m.quant.four[set+plane][i.qpc[plane-1]][:]
		var dc [4]int16
		n, err := m.block(dc[:], chromaDC, plane, 0, 0, 4, ascending[:], nil)
		if err != nil {
			return err
		}
		if n > 0 {
			i.dc |= 1 << plane
			a, b, c, d := int32(dc[0]), int32(dc[1]), int32(dc[2]), int32(dc[3])
			to := m.coefs[(12+plane*4)*16:][:64]
			scale := by[0] >> 2
			to[0] = int16((a + b + c + d) * scale >> 5)
			to[16] = int16((a - b + c - d) * scale >> 5)
			to[32] = int16((a + b - c - d) * scale >> 5)
			to[48] = int16((a - b - c + d) * scale >> 5)
		}
	}
	if pattern>>4 != 2 {
		return nil
	}
	for plane := 1; plane < 3; plane++ {
		by := m.quant.four[set+plane][i.qpc[plane-1]][1:]
		for b := range 4 {
			n, err := m.block(m.coefs[(12+plane*4+b)*16:][:16], chromaAC, plane, b&1, b>>1, 15, zigzag4[1:], by)
			if err != nil {
				return err
			}
			i.counts[12+plane*4+b] = uint8(n)
		}
	}
	return nil
}
