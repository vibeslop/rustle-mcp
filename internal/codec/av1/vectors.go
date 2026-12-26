package av1

// Motion vectors: how they are guessed from the blocks around and from earlier frames, and
// what is read on top (7.9, 7.10 and 5.11.26 to 5.11.32).

// candidate is one guess, a pair for blocks made from two pictures.
type candidate struct {
	mvs    [2]vector
	weight int
}

// vectors is what guessing the vectors of a block gives.
type vectors struct {
	stack       [10]candidate
	found       int
	global      [2]vector
	newContext  int
	refContext  int
	zeroContext int
	pick        int // RefMvIdx

	matched  bool
	newCount int

	samples [8][4]int32 // for a local warp: where in this picture, and where in the other
	sampled int
	scanned int
}

const nearWeight = 640 // of candidates next to the block

func round2Signed(v, n int) int {
	if v < 0 {
		return -((-v + 1<<n>>1) >> n)
	}
	return (v + 1<<n>>1) >> n
}

// lower drops the fraction bits that the frame's vectors don't have.
func (h *header) lower(v vector) vector {
	if h.precise {
		return v
	}
	one := func(v int16) int16 {
		if h.integerMv {
			if v > 0 {
				return (v + 3) >> 3 << 3
			}
			return -((3 - v) >> 3 << 3)
		}
		if v&1 != 0 {
			if v > 0 {
				return v - 1
			}
			return v + 1
		}
		return v
	}
	return vector{one(v.y), one(v.x)}
}

// globalVector is how the camera's motion moves the middle of the block.
func (t *tile) globalVector(ref int8) vector {
	if ref <= intraFrame {
		return vector{}
	}
	w := &t.h.warps[ref]
	var v vector
	switch w.kind {
	case identity:
		return v
	case translation:
		v = vector{int16(w.p[0] >> (gmBits - 3)), int16(w.p[1] >> (gmBits - 3))}
	default:
		x, y := int(t.col)*4+t.w4*2-1, int(t.row)*4+t.h4*2-1
		dx := (int(w.p[2])-1<<gmBits)*x + int(w.p[3])*y + int(w.p[0])
		dy := int(w.p[4])*x + (int(w.p[5])-1<<gmBits)*y + int(w.p[1])
		if t.h.precise {
			v = vector{int16(round2Signed(dy, gmBits-3)), int16(round2Signed(dx, gmBits-3))}
		} else {
			v = vector{int16(round2Signed(dy, gmBits-2) * 2), int16(round2Signed(dx, gmBits-2) * 2)}
		}
	}
	return t.h.lower(v)
}

func hasNew(mode uint8) bool {
	switch mode {
	case newmv, newNewmv, nearNewmv, newNearmv, nearestNewmv, newNearestmv:
		return true
	}
	return false
}

// findVectors lists the likely vectors, the likeliest first (7.10.2).
func (t *tile) findVectors(compound bool) {
	v := &t.vectors
	v.found, v.newCount, v.matched, v.zeroContext = 0, 0, false, 0
	v.global[0] = t.globalVector(t.refs[0])
	if compound {
		v.global[1] = t.globalVector(t.refs[1])
	}
	match := func() bool {
		m := v.matched
		v.matched = false
		return m
	}
	t.scanRow(-1, compound)
	above := match()
	t.scanCol(-1, compound)
	left := match()
	if max(t.w4, t.h4) <= 16 {
		t.scanPoint(-1, t.w4, compound)
	}
	above = match() || above
	close := toInt(above) + toInt(left)
	near, isNew := v.found, v.newCount > 0
	for i := range near {
		v.stack[i].weight += nearWeight
	}
	if t.h.useRefMvs {
		t.scanEarlier(compound)
	}
	t.scanPoint(-1, -1, compound)
	above = match() || above
	t.scanRow(-3, compound)
	above = match() || above
	t.scanCol(-3, compound)
	left = match() || left
	if t.h4 > 1 {
		t.scanRow(-5, compound)
	}
	above = match() || above
	if t.w4 > 1 {
		t.scanCol(-5, compound)
	}
	left = match() || left
	total := toInt(above) + toInt(left)
	v.sort(0, near)
	v.sort(near, v.found)
	if v.found < 2 {
		t.scanOthers(compound)
	}
	switch close {
	case 0:
		v.newContext, v.refContext = min(total, 1), total
	case 1:
		v.newContext, v.refContext = 3-toInt(isNew), 2+total
	default:
		v.newContext, v.refContext = 5-toInt(isNew), 5
	}
	for i := range v.found {
		for list := range 1 + toInt(compound) {
			v.stack[i].mvs[list] = t.clampVector(v.stack[i].mvs[list], 128+t.h4*32, 128+t.w4*32)
		}
	}
}

func (t *tile) clampVector(v vector, borderY, borderX int) vector {
	one := func(v int16, at, size, end, border int) int16 {
		return int16(max(-at*32-border, min(int(v), (end-size-at)*32+border)))
	}
	return vector{one(v.y, int(t.row), t.h4, t.h.miRows, borderY), one(v.x, int(t.col), t.w4, t.h.miCols, borderX)}
}

// sort puts the heaviest of a part of the stack first, keeping the order of equals.
func (v *vectors) sort(from, to int) {
	for i := from + 1; i < to; i++ {
		for j := i; j > from && v.stack[j-1].weight < v.stack[j].weight; j-- {
			v.stack[j-1], v.stack[j] = v.stack[j], v.stack[j-1]
		}
	}
}

func (v *vectors) drlContext(i int) int {
	if i+1 >= v.found {
		return 0
	}
	if v.stack[i].weight < nearWeight {
		return 2
	}
	return toInt(v.stack[i+1].weight < nearWeight)
}

func (t *tile) scanRow(dy int, compound bool) {
	dx := 0
	end := min(t.w4, t.h.miCols-int(t.col), 16)
	far := dy < -1
	if far {
		dy += int(t.row) & 1
		dx = 1 - int(t.col)&1
	}
	for i := 0; i < end; {
		b := t.at(int(t.row)+dy, int(t.col)+dx+i)
		if b == nil {
			return
		}
		i += t.near(b, t.w4, int(blockWide4[b.size]), far && dy < -1, compound)
	}
}

func (t *tile) scanCol(dx int, compound bool) {
	dy := 0
	end := min(t.h4, t.h.miRows-int(t.row), 16)
	far := dx < -1
	if far {
		dx += int(t.col) & 1
		dy = 1 - int(t.row)&1
	}
	for i := 0; i < end; {
		b := t.at(int(t.row)+dy+i, int(t.col)+dx)
		if b == nil {
			return
		}
		i += t.near(b, t.h4, int(blockHigh4[b.size]), far && dx < -1, compound)
	}
}

// near adds a neighbor along a side of `side`, weighed by how much of the side it covers,
// and returns that.
func (t *tile) near(b *block, side, size int, far, compound bool) int {
	n := min(side, size)
	if far {
		n = max(2, n)
	}
	if side >= 16 {
		n = max(4, n)
	}
	t.addBlock(b, n*2, compound)
	return n
}

func (t *tile) scanPoint(dy, dx int, compound bool) {
	if b := t.at(int(t.row)+dy, int(t.col)+dx); b != nil {
		t.addBlock(b, 4, compound)
	}
}

func (t *tile) addBlock(b *block, weight int, compound bool) {
	if !b.inter {
		return
	}
	large := min(blockWide4[b.size], blockHigh4[b.size]) >= 2
	var c candidate
	if compound {
		if b.refs != t.refs {
			return
		}
		c.mvs = b.mvs
		for i := range c.mvs {
			if b.mode == globalGlobalmv && t.h.warps[t.refs[i]].kind > translation && large {
				c.mvs[i] = t.global[i]
			}
			c.mvs[i] = t.h.lower(c.mvs[i])
		}
		t.add(c, weight, b)
		return
	}
	for list, ref := range b.refs {
		if ref != t.refs[0] {
			continue
		}
		if c.mvs[0] = b.mvs[list]; (b.mode == globalmv || b.mode == globalGlobalmv) && t.refs[0] > intraFrame && t.h.warps[t.refs[0]].kind > translation && large {
			c.mvs[0] = t.global[0]
		}
		c.mvs[0] = t.h.lower(c.mvs[0])
		t.add(c, weight, b)
	}
}

// add puts a candidate on the stack, or adds its weight to the one that is the same.
func (t *tile) add(c candidate, weight int, b *block) {
	if b != nil {
		t.matched = true
		if hasNew(b.mode) {
			t.newCount++
		}
	}
	for i := range t.found {
		if t.stack[i].mvs == c.mvs {
			t.stack[i].weight += weight
			return
		}
	}
	if t.found < 8 {
		c.weight = weight
		t.stack[t.found] = c
		t.found++
	}
}

// scanEarlier adds what the motion of earlier frames says about this place (7.10.2.5).
func (t *tile) scanEarlier(compound bool) {
	stepY, stepX := 2, 2
	if t.h4 >= 16 {
		stepY = 4
	}
	if t.w4 >= 16 {
		stepX = 4
	}
	for y := 0; y < min(t.h4, 16); y += stepY {
		for x := 0; x < min(t.w4, 16); x += stepX {
			t.addEarlier(y, x, compound)
		}
	}
	if min(t.h4, t.w4) >= 2 && max(t.h4, t.w4) < 16 {
		for _, p := range [3][2]int{{t.h4, -2}, {t.h4, t.w4}, {t.h4 - 2, t.w4}} {
			if y, x := int(t.row)&15+p[0], int(t.col)&15+p[1]; y < 16 && x >= 0 && x < 16 {
				t.addEarlier(p[0], p[1], compound)
			}
		}
	}
}

func (t *tile) addEarlier(dy, dx int, compound bool) {
	row, col := (int(t.row)+dy)|1, (int(t.col)+dx)|1
	if !t.inside(row, col) {
		return
	}
	middle := dy == 0 && dx == 0
	if middle {
		t.zeroContext = 1
	}
	m := &t.motionField[row>>1*(t.h.miCols>>1)+col>>1]
	if m.span == 0 {
		return
	}
	var c candidate
	still := true
	for list := range 1 + toInt(compound) {
		v := t.h.lower(project(m.mv, t.away[t.refs[list]], int(m.span)))
		c.mvs[list] = v
		still = still && abs(int(v.y)-int(t.global[list].y)) < 16 && abs(int(v.x)-int(t.global[list].x)) < 16
	}
	if middle && still {
		t.zeroContext = 0
	}
	t.add(c, 2, nil)
}

// scanOthers fills up the stack with vectors to other pictures, and the camera's motion
// (7.10.2.12).
func (t *tile) scanOthers(compound bool) {
	var same, other [2][2]vector
	var sameCount, otherCount [2]int
	turned := func(v vector, from, to int8) vector {
		if t.h.backward[from] != (to > intraFrame && t.h.backward[to]) {
			return vector{-v.y, -v.x}
		}
		return v
	}
	add := func(b *block) {
		for list, ref := range b.refs {
			if ref <= intraFrame {
				continue
			}
			v := b.mvs[list]
			if !compound {
				v = turned(v, ref, t.refs[0])
				known := false
				for i := range t.found {
					known = known || t.stack[i].mvs[0] == v
				}
				if !known {
					t.stack[t.found] = candidate{mvs: [2]vector{v}, weight: 2}
					t.found++
				}
				continue
			}
			for i, want := range t.refs {
				if ref == want && sameCount[i] < 2 {
					same[i][sameCount[i]] = v
					sameCount[i]++
				} else if otherCount[i] < 2 {
					other[i][otherCount[i]] = turned(v, ref, want)
					otherCount[i]++
				}
			}
		}
	}
	n := min(16, t.w4, t.h4, t.h.miCols-int(t.col), t.h.miRows-int(t.row))
	for i := 0; i < n && t.found < 2; {
		b := t.at(int(t.row)-1, int(t.col)+i)
		if b == nil {
			break
		}
		add(b)
		i += int(blockWide4[b.size])
	}
	for i := 0; i < n && t.found < 2; {
		b := t.at(int(t.row)+i, int(t.col)-1)
		if b == nil {
			break
		}
		add(b)
		i += int(blockHigh4[b.size])
	}
	if !compound {
		for i := t.found; i < 2; i++ {
			t.stack[i].mvs[0] = t.global[0]
		}
		return
	}
	var both [2][2]vector
	for list := range 2 {
		k := copyVectors(&both, list, 0, same[list][:sameCount[list]])
		k = copyVectors(&both, list, k, other[list][:otherCount[list]])
		for ; k < 2; k++ {
			both[k][list] = t.global[list]
		}
	}
	if t.found == 1 {
		if both[0] == t.stack[0].mvs {
			both[0] = both[1]
		}
		t.stack[1] = candidate{mvs: both[0], weight: 2}
	} else {
		t.stack[0], t.stack[1] = candidate{mvs: both[0], weight: 2}, candidate{mvs: both[1], weight: 2}
	}
	t.found = 2
}

func copyVectors(to *[2][2]vector, list, at int, from []vector) int {
	for _, v := range from {
		if at == 2 {
			break
		}
		to[at][list] = v
		at++
	}
	return at
}

// assignVectors sets the block's vectors: a guess, or a guess and what is read (5.11.26).
func (t *tile) assignVectors(compound bool) {
	if t.intrabc {
		v := t.stack[0].mvs[0]
		if v == (vector{}) {
			v = t.stack[1].mvs[0]
		}
		if v == (vector{}) {
			size := 64 << toInt(t.seq.super128)
			if int(t.row)-size/4 < t.rowStart {
				v.x = int16(-(size + 256) * 8)
			} else {
				v.y = int16(-size * 8)
			}
		}
		v = vector{v.y >> 3 << 3, v.x >> 3 << 3}
		t.mvs[0] = t.readVector(v, 1)
		return
	}
	for i := range 1 + toInt(compound) {
		var kind int
		switch t.mode {
		case newmv, newNewmv:
			kind = newmv
		case nearestmv, nearestNearestmv:
			kind = nearestmv
		case nearmv, nearNearmv:
			kind = nearmv
		case globalmv, globalGlobalmv:
			kind = globalmv
		case nearestNewmv:
			kind = nearestmv + i*(newmv-nearestmv)
		case newNearestmv:
			kind = newmv + i*(nearestmv-newmv)
		case nearNewmv:
			kind = nearmv + i*(newmv-nearmv)
		case newNearmv:
			kind = newmv + i*(nearmv-newmv)
		}
		if kind == globalmv {
			t.mvs[i] = t.global[i]
			continue
		}
		at := t.pick
		if kind == nearestmv || kind == newmv && t.found <= 1 {
			at = 0
		}
		v := t.stack[at].mvs[i]
		if kind == newmv {
			v = t.readVector(v, 0)
		}
		t.mvs[i] = v
	}
}

// readVector reads what to add to a guess; intra block copies have their own odds.
func (t *tile) readVector(guess vector, set int) vector {
	joint := t.symbol(mvJointCdf+set*5, 4)
	if joint == mvJointHzvnz || joint == mvJointHnzvnz {
		guess.y += t.readVectorPart(set*2 + 0)
	}
	if joint == mvJointHnzvz || joint == mvJointHnzvnz {
		guess.x += t.readVectorPart(set*2 + 1)
	}
	return guess
}

func (t *tile) readVectorPart(part int) int16 {
	negative := t.flag(mvSignCdf + part*3)
	class := t.symbol(mvClassCdf+part*12, 11)
	whole, from := 0, 0
	fractionAt, preciseAt := mvFrCdf+part*5, mvHpCdf+part*3
	if class == 0 {
		whole = toInt(t.flag(mvClass0BitCdf + part*3))
		fractionAt, preciseAt = mvClass0FrCdf+(part*2+whole)*5, mvClass0HpCdf+part*3
	} else {
		for i := range class {
			whole |= toInt(t.flag(mvBitCdf+(part*10+i)*3)) << i
		}
		from = 2 << (class + 2)
	}
	fraction, last := 3, 1
	if !t.h.integerMv {
		fraction = t.symbol(fractionAt, 4)
		if t.h.precise {
			last = toInt(t.flag(preciseAt))
		}
	}
	v := int16(from + whole<<3 | fraction<<1 | last)
	v++
	if negative {
		return -v
	}
	return v
}

// overlappable is whether a neighbor could blend into the block (7.10.3).
func (t *tile) overlappable() bool {
	r, c := int(t.row), int(t.col)
	if t.above != nil {
		for x := c; x < min(t.h.miCols, c+t.w4); x += 2 {
			if b := t.at(r-1, x|1); b != nil && b.refs[0] > intraFrame {
				return true
			}
		}
	}
	if t.left != nil {
		for y := r; y < min(t.h.miRows, r+t.h4); y += 2 {
			if b := t.at(y|1, c-1); b != nil && b.refs[0] > intraFrame {
				return true
			}
		}
	}
	return false
}

// findSamples lists how the neighbors move, to tell how the block is warped (7.10.4).
func (t *tile) findSamples() {
	t.sampled, t.scanned = 0, 0
	r, c := int(t.row), int(t.col)
	corner, right := true, true
	if t.above != nil {
		if w := int(blockWide4[t.above.size]); t.w4 <= w {
			offset := -(c & (w - 1))
			corner = offset >= 0
			right = offset+w <= t.w4
			t.addSample(r-1, c)
		} else {
			for x := 0; x < min(t.w4, t.h.miCols-c); {
				w := int(blockWide4[t.at(r-1, c+x).size])
				t.addSample(r-1, c+x)
				x += min(t.w4, w)
			}
		}
	}
	if t.left != nil {
		if h := int(blockHigh4[t.left.size]); t.h4 <= h {
			corner = corner && r&(h-1) == 0
			t.addSample(r, c-1)
		} else {
			for y := 0; y < min(t.h4, t.h.miRows-r); {
				h := int(blockHigh4[t.at(r+y, c-1).size])
				t.addSample(r+y, c-1)
				y += min(t.h4, h)
			}
		}
	}
	if corner {
		t.addSample(r-1, c-1)
	}
	if right && max(t.w4, t.h4) <= 16 {
		t.addSample(r-1, c+t.w4)
	}
	if t.sampled == 0 && t.scanned > 0 {
		t.sampled = 1
	}
}

func (t *tile) addSample(row, col int) {
	b := t.at(row, col)
	if t.scanned >= 8 || b == nil || b.refs[0] != t.refs[0] || b.refs[1] != noFrame {
		return
	}
	y := b.row*4 + int32(blockHigh4[b.size])*2 - 1
	x := b.col*4 + int32(blockWide4[b.size])*2 - 1
	v := b.mvs[0]
	apart := abs(int(v.y)-int(t.mvs[0].y)) + abs(int(v.x)-int(t.mvs[0].x))
	valid := apart <= max(16, min(max(t.w4, t.h4)*4, 112))
	t.scanned++
	if !valid && t.scanned > 1 {
		return
	}
	t.samples[t.sampled] = [4]int32{y * 8, x * 8, y*8 + int32(v.y), x*8 + int32(v.x)}
	if valid {
		t.sampled++
	}
}

// moved is a vector of an earlier frame and how many frames it spans, 0 for none.
type moved struct {
	mv   vector
	span int8
}

// project scales a vector over span frames to one over n.
func project(v vector, n, span int) vector {
	factor := max(-31, min(n, 31)) * int(divMult[min(span, 31)])
	one := func(v int16) int16 {
		return int16(max(-1<<14+1, min(round2Signed(int(v)*factor, 14), 1<<14-1)))
	}
	return vector{one(v.y), one(v.x)}
}

// estimateMotion works out how the frame's places moved from the vectors that earlier
// decoded frames kept (7.9).
func (d *job) estimateMotion() {
	h := d.h
	w, high := h.miCols>>1, h.miRows>>1
	for _, r := range d.from[lastFrame:] {
		<-r.parsed
	}
	d.motionField = sized(d.motionField, w*high)
	clear(d.motionField)
	for ref := lastFrame; ref <= altrefFrame; ref++ {
		d.away[ref] = d.seq.distance(h.orderHint, h.hints[ref])
	}
	left := 1 // how many more frames to use, less one
	use := func(ref, sign int) bool {
		s := d.from[ref]
		if s.miRows != h.miRows || s.miCols != h.miCols || s.kind == intraOnlyFrame || s.kind == keyFrame {
			return false
		}
		toHere := d.seq.distance(h.hints[ref], h.orderHint)
		if abs(toHere) > 31 {
			return true
		}
		for y := range high {
			for x := range w {
				saved := &s.motion[y*w+x]
				if saved.ref <= intraFrame {
					continue
				}
				span := d.seq.distance(h.hints[ref], s.hints[saved.ref])
				if span > 31 || span <= 0 {
					continue
				}
				v := project(saved.mv, toHere*sign, span)
				toY, okY := place(y, int(v.y), sign, high, 0)
				toX, okX := place(x, int(v.x), sign, w, 8)
				if okY && okX {
					d.motionField[toY*w+toX] = moved{saved.mv, int8(span)}
				}
			}
		}
		return true
	}
	if d.from[lastFrame].hints[altrefFrame] != h.hints[goldenFrame] {
		use(lastFrame, -1)
	}
	for _, ref := range [3]int{bwdrefFrame, altref2Frame, altrefFrame} {
		if h.backward[ref] && (ref != altrefFrame || left >= 0) && use(ref, 1) {
			left--
		}
	}
	if left >= 0 {
		use(last2Frame, -1)
	}
}

// place is where a projected vector leads, and whether that is close enough to use.
func place(at, delta, sign, end, reach int) (int, bool) {
	offset := delta >> 6
	if delta < 0 {
		offset = -(-delta >> 6)
	}
	base := at &^ 7
	at += sign * offset
	return at, at >= 0 && at < end && at >= base-reach && at < base+8+reach
}

func sized[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}
