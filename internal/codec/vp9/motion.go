package vp9

// motionModes reads which frames a block is predicted from, and its motion (6.4.16).
func (c *coder) motionModes(b *block) {
	h := c.h
	c.readReferences(b)
	n := 1 + boolToInt(b.ref[1] > inside)
	var closest, close, best [2]vector
	var ctx uint8
	for i := range n {
		list, around := c.candidates(b, b.ref[i], -1)
		if i == 0 {
			ctx = around
		}
		for k, v := range list {
			if !h.eighths || !small(v) {
				v.y, v.x = even(v.y), even(v.x)
			}
			list[k] = c.clamp(b, v, (160-4)<<3)
		}
		closest[i], close[i], best[i] = list[0], list[1], list[0]
	}
	readMode := func() uint8 {
		m := c.b.Tree(motionTree, c.chances.motion[ctx][:])
		c.counts.motion[ctx][m]++
		return nearest + uint8(m)
	}
	if h.has(b.segment, useSkip) {
		b.mode = zero
		if b.size < square8 {
			c.bad = true
			return
		}
	} else if b.size >= square8 {
		b.mode = readMode()
	}
	b.filter = h.filter
	if h.filter == switchable {
		above, left := uint8(3), uint8(3)
		if c.above != nil && c.above.inter {
			above = c.above.filter
		}
		if c.left != nil && c.left.inter {
			left = c.left.filter
		}
		ctx := uint8(3)
		if left == above || above == 3 {
			ctx = left
		} else if left == 3 {
			ctx = above
		}
		f := c.b.Tree(filterTree, c.chances.filter[ctx][:])
		c.counts.filter[ctx][f]++
		b.filter = uint8(f)
	}
	assign := func(closest, close *[2]vector) (v [2]vector) {
		switch b.mode {
		case nearest:
			return *closest
		case near:
			return *close
		case fresh:
			for i := range n {
				v[i] = c.readVector(best[i])
			}
		}
		return v
	}
	if b.size >= square8 {
		v := assign(&closest, &close)
		for i := range n {
			b.motion[i] = [4]vector{v[i], v[i], v[i], v[i]}
		}
		return
	}
	w, high := wide4[b.size], high4[b.size]
	for y := 0; y < 2; y += high {
		for x := 0; x < 2; x += w {
			part := y*2 + x
			b.mode = readMode()
			if b.mode == nearest || b.mode == near {
				for i := range n {
					closest[i], close[i] = c.around(b, i, part)
				}
			}
			v := assign(&closest, &close)
			for i := range n {
				b.motion[i][part] = v[i]
				if w == 2 {
					b.motion[i][part+1] = v[i]
				}
				if high == 2 {
					b.motion[i][part+2] = v[i]
				}
			}
		}
	}
}

// small is whether a vector is short enough to have eighths.
func small(v vector) bool {
	return v.y < 64 && v.y > -64 && v.x < 64 && v.x > -64
}

func even(v int16) int16 {
	if v&1 != 0 {
		if v > 0 {
			return v - 1
		}
		return v + 1
	}
	return v
}

// clamp keeps a vector from pointing further than border past the frame.
func (c *coder) clamp(b *block, v vector, border int) vector {
	top, left := -c.row*64, -c.column*64
	bottom, right := (c.rows-high8[b.size]-c.row)*64, (c.columns-wide8[b.size]-c.column)*64
	return vector{
		int16(max(min(int(v.y), bottom+border), top-border)),
		int16(max(min(int(v.x), right+border), left-border)),
	}
}

type found struct {
	list [2]vector
	n    int
}

func (f *found) add(v vector) {
	if f.n == 0 || f.n == 1 && v != f.list[0] {
		f.list[f.n] = v
		f.n++
	}
}

// addOther adds the motion of a block that refers to other frames, turned around if they are
// on the other side in time.
func (f *found) addOther(ref int8, bias *[4]uint8, refs [2]int8, a, b vector) {
	turn := func(v vector, from int8) vector {
		if bias[from] != bias[ref] {
			return vector{-v.y, -v.x}
		}
		return v
	}
	if refs[0] > inside && refs[0] != ref {
		f.add(turn(a, refs[0]))
	}
	if refs[1] > inside && refs[1] != ref && a != b {
		f.add(turn(b, refs[1]))
	}
}

// candidates finds the motion of nearby blocks, for one part of a small block or for all of
// a block (6.5.1), and the context their modes make.
func (c *coder) candidates(b *block, ref int8, part int) ([2]vector, uint8) {
	var f found
	var counter uint8
	var blocks [8]*block
	any := false
	for i, at := range &nearby[b.size] {
		row, column := c.row+int(at[0]), c.column+int(at[1])
		if row < 0 || row >= c.rows || column < c.first || column >= c.end {
			continue
		}
		q := c.grid[row*c.columns+column]
		blocks[i], any = q, true
		if i < 2 {
			counter += modeCount[q.mode]
		} else if f.n == 2 {
			break
		}
		for k, r := range q.ref {
			if r != ref {
				continue
			}
			which := 3
			if i < 2 && part >= 0 {
				// The part of it that is next to this one.
				if at[1] == 0 {
					which = [4]int{2, 3, 2, 3}[part]
				} else {
					which = [4]int{1, 1, 3, 3}[part]
				}
			}
			f.add(q.motion[k][which])
			break
		}
	}
	if f.n < 2 {
		var before *block
		if c.inherit {
			before = c.lastGrid[c.row*c.columns+c.column]
			for k, r := range before.ref {
				if r == ref {
					f.add(before.motion[k][3])
					break
				}
			}
		}
		if any && f.n < 2 {
			for _, q := range &blocks {
				if q != nil {
					f.addOther(ref, &c.h.bias, q.ref, q.motion[0][3], q.motion[1][3])
				}
			}
		}
		if before != nil && f.n < 2 {
			f.addOther(ref, &c.h.bias, before.ref, before.motion[0][3], before.motion[1][3])
		}
	}
	for i, v := range f.list {
		f.list[i] = c.clamp(b, v, 128)
	}
	return f.list, modeContext[min(counter, 18)]
}

// around is the motion near one part of a small block, which may be that of the parts before
// it (6.5.14).
func (c *coder) around(b *block, which, part int) (vector, vector) {
	list, _ := c.candidates(b, b.ref[which], part)
	mine := &b.motion[which]
	var tries []vector
	switch part {
	case 0:
		return list[0], list[1]
	case 1, 2:
		tries = []vector{mine[0], list[0], list[1]}
	default:
		tries = []vector{mine[2], mine[1], mine[0], list[0], list[1]}
	}
	for _, v := range tries[1:] {
		if v != tries[0] {
			return tries[0], v
		}
	}
	return tries[0], vector{}
}

func (c *coder) readVector(best vector) vector {
	eighths := c.h.eighths && small(best)
	joint := c.b.Tree(fourTree, c.chances.joint[:])
	c.counts.joint[joint]++
	if joint >= 2 {
		best.y += c.readDistance(0, eighths)
	}
	if joint&1 != 0 {
		best.x += c.readDistance(1, eighths)
	}
	return best
}

func (c *coder) readDistance(way int, eighths bool) int16 {
	b, p, n := &c.b, &c.chances, &c.counts
	sign := b.Read(p.sign[way])
	n.sign[way][sign]++
	class := b.Tree(classTree, p.class[way][:])
	n.class[way][class]++
	var size, whole, fraction int
	eighth := 1 // counted even when it isn't read
	if class == 0 {
		whole = b.Read(p.small[way])
		n.small[way][whole]++
		fraction = b.Tree(fourTree, p.smallFraction[way][whole][:])
		n.smallFraction[way][whole][fraction]++
		if eighths {
			eighth = b.Read(p.smallEighth[way])
		}
		n.smallEighth[way][eighth]++
	} else {
		for i := range class {
			bit := b.Read(p.bits[way][i])
			n.bits[way][i][bit]++
			whole |= bit << i
		}
		size = 2 << (class + 2)
		fraction = b.Tree(fourTree, p.fraction[way][:])
		n.fraction[way][fraction]++
		if eighths {
			eighth = b.Read(p.eighth[way])
		}
		n.eighth[way][eighth]++
	}
	size += whole<<3 | fraction<<1 | eighth
	size++
	if sign != 0 {
		size = -size
	}
	return int16(size)
}

// readReferences reads which frames a block is predicted from (6.4.17). The contexts are
// those of 9.3.2, by what the blocks above and to the left are predicted from.
func (c *coder) readReferences(b *block) {
	if c.h.has(b.segment, useReference) {
		b.ref[0] = int8(c.h.data[b.segment][useReference])
		if b.ref[0] == inside {
			c.bad = true
		}
		return
	}
	pair := c.pairs == two
	if c.pairs == either {
		ctx := c.pairContext()
		bit := c.b.Read(c.chances.compound[ctx])
		c.counts.compound[ctx][bit]++
		pair = bit != 0
	}
	if pair {
		ctx := c.variedContext()
		bit := c.b.Read(c.chances.pair[ctx])
		c.counts.pair[ctx][bit]++
		i := c.h.bias[c.fixed]
		b.ref[i], b.ref[1-i] = c.fixed, c.varied[bit]
		return
	}
	ctx := c.lastContext()
	bit := c.b.Read(c.chances.single[ctx][0])
	c.counts.single[ctx][0][bit]++
	b.ref[0] = last
	if bit != 0 {
		ctx = c.goldenContext()
		bit = c.b.Read(c.chances.single[ctx][1])
		c.counts.single[ctx][1][bit]++
		b.ref[0] = golden + int8(bit)
	}
}

func (b *block) single() bool { return b.ref[1] == inside }

func (b *block) uses(ref int8) bool { return b.ref[0] == ref || b.ref[1] == ref }

func (c *coder) pairContext() int {
	a, l := c.above, c.left
	if a == nil {
		a, l = l, nil
	}
	switch {
	case a == nil:
		return 1
	case l == nil:
		if a.single() {
			return boolToInt(a.ref[0] == c.fixed)
		}
		return 3
	case a.single() && l.single():
		return boolToInt((a.ref[0] == c.fixed) != (l.ref[0] == c.fixed))
	case a.single():
		return 2 + boolToInt(a.ref[0] == c.fixed || !a.inter)
	case l.single():
		return 2 + boolToInt(l.ref[0] == c.fixed || !l.inter)
	}
	return 4
}

func (c *coder) variedContext() int {
	a, l := c.above, c.left
	// The one of a block's references that varies, or its only one.
	varied := func(b *block) int8 {
		if b.single() {
			return b.ref[0]
		}
		return b.ref[1-c.h.bias[c.fixed]]
	}
	if a == nil {
		a, l = l, nil
	}
	if a == nil {
		return 2
	}
	if l == nil {
		if !a.inter {
			return 2
		}
		return (4 - boolToInt(a.single())) * boolToInt(varied(a) != c.varied[1])
	}
	if !a.inter && !l.inter {
		return 2
	}
	if !l.inter {
		a, l = l, a
	}
	if !a.inter {
		return 1 + 2*boolToInt(varied(l) != c.varied[1])
	}
	va, vl := varied(a), varied(l)
	switch {
	case va == vl && va == c.varied[1]:
		return 0
	case a.single() && l.single():
		switch {
		case va == c.fixed && vl == c.varied[0] || vl == c.fixed && va == c.varied[0]:
			return 4
		case va == vl:
			return 3
		}
		return 1
	case a.single() || l.single():
		paired, alone := va, vl
		if a.single() {
			paired, alone = vl, va
		}
		switch {
		case paired == c.varied[1] && alone != c.varied[1]:
			return 1
		case alone == c.varied[1] && paired != c.varied[1]:
			return 2
		}
		return 4
	case va == vl:
		return 4
	}
	return 2
}

func (c *coder) lastContext() int {
	a, l := c.above, c.left
	if a == nil {
		a, l = l, nil
	}
	if a == nil {
		return 2
	}
	alone := func(b *block) int {
		switch {
		case !b.inter:
			return 2
		case b.single():
			return 4 * boolToInt(b.ref[0] == last)
		}
		return 1 + boolToInt(b.uses(last))
	}
	switch {
	case l == nil || !l.inter:
		return alone(a)
	case !a.inter:
		return alone(l)
	case a.single() && l.single():
		return 2*boolToInt(a.ref[0] == last) + 2*boolToInt(l.ref[0] == last)
	case !a.single() && !l.single():
		return 1 + boolToInt(a.uses(last) || l.uses(last))
	}
	if !a.single() {
		a, l = l, a
	}
	return 3*boolToInt(a.ref[0] == last) + boolToInt(l.uses(last))
}

func (c *coder) goldenContext() int {
	a, l := c.above, c.left
	if a == nil {
		a, l = l, nil
	}
	if a == nil {
		return 2
	}
	is := func(b *block) int { return boolToInt(b.uses(golden)) }
	if l == nil {
		switch {
		case !a.inter || a.single() && a.ref[0] == last:
			return 2
		case a.single():
			return 4 * is(a)
		}
		return 3 * is(a)
	}
	if !a.inter {
		a, l = l, a
	}
	switch {
	case !a.inter:
		return 2
	case !l.inter:
		switch {
		case !a.single():
			return 1 + 2*is(a)
		case a.ref[0] == last:
			return 3
		}
		return 4 * is(a)
	case a.single() && l.single():
		switch {
		case a.ref[0] == last && l.ref[0] == last:
			return 3
		case a.ref[0] == last:
			return 4 * is(l)
		case l.ref[0] == last:
			return 4 * is(a)
		}
		return 2*is(a) + 2*is(l)
	case !a.single() && !l.single():
		if a.ref == l.ref {
			return 3 * is(a)
		}
		return 2
	}
	if !a.single() {
		a, l = l, a
	}
	switch a.ref[0] {
	case golden:
		return 3 + is(l)
	case altref:
		return is(l)
	}
	return 1 + 2*is(l)
}
