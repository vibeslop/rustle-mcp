package av1

// What an inter frame's blocks say about themselves (5.11.18 to 5.11.32).

func (t *tile) interFrameInfo() {
	t.interSegment(true)
	t.skipMode = t.readSkipMode()
	if t.skipMode {
		t.skip = true
	} else {
		t.readSkip()
	}
	if !t.h.segFirst {
		t.interSegment(false)
	}
	t.lossless = t.h.lossless[t.segment]
	t.readCdef()
	t.readQuantDelta()
	t.readFilterDelta()
	t.readDeltas = false
	if t.inter = t.readInter(); t.inter {
		t.interInfo()
		return
	}
	t.mode = uint8(t.symbol(yModeCdf+int(sizeGroup[t.size])*14, 13))
	t.intraModes()
}

// interSegment is called before the skip flag and again after it.
func (t *tile) interSegment(first bool) {
	if !t.h.segments {
		return
	}
	r, c := int(t.row), int(t.col)
	guess := uint8(0)
	if t.lastSegments != nil {
		guess = 7
		for y := range min(t.h4, t.h.miRows-r) {
			for _, s := range t.lastSegments[(r+y)*t.h.miCols+c:][:min(t.w4, t.h.miCols-c)] {
				guess = min(guess, s)
			}
		}
	}
	if !t.h.updateMap {
		t.segment = guess
		return
	}
	if first && !t.h.segFirst {
		return
	}
	told := uint8(0)
	if !first && t.skip {
		t.readSegment()
	} else if t.h.temporalMap {
		if t.flag(segmentIDPredictedCdf + 3*int(t.leftSeg[r&31]+t.aboveSeg[c])) {
			told, t.segment = 1, guess
		} else {
			t.readSegment()
		}
	} else {
		t.readSegment()
		return
	}
	for i := range t.w4 {
		t.aboveSeg[c+i] = told
	}
	for i := range t.h4 {
		t.leftSeg[r&31+i] = told
	}
}

func (t *tile) readSkipMode() bool {
	if t.active(segSkip) || t.active(segRef) || t.active(segGlobal) || !t.h.skipMode || min(t.w4, t.h4) < 2 {
		return false
	}
	return t.flag(skipModeCdf + 3*t.count(func(b *block) bool { return b.skipMode }))
}

func (t *tile) readInter() bool {
	switch {
	case t.skipMode:
		return true
	case t.active(segRef):
		return t.h.features[t.segment][segRef] != intraFrame
	case t.active(segGlobal):
		return true
	}
	n := t.count((*block).intra)
	context := n * 2
	if t.above != nil && t.left != nil {
		if context = n; n == 2 {
			context = 3
		}
	}
	return t.flag(isInterCdf + context*3)
}

func (t *tile) interInfo() {
	t.readRefs()
	compound := t.refs[1] > intraFrame
	t.findVectors(compound)
	switch {
	case t.skipMode:
		t.mode = nearestNearestmv
	case t.active(segSkip) || t.active(segGlobal):
		t.mode = globalmv
	case compound:
		context := int(compoundModeCtxMap[t.refContext>>1][min(t.newContext, 4)])
		t.mode = uint8(nearestNearestmv + t.symbol(compoundModeCdf+context*9, 8))
	case !t.flag(newMvCdf + t.newContext*3):
		t.mode = newmv
	case !t.flag(zeroMvCdf + t.zeroContext*3):
		t.mode = globalmv
	case !t.flag(refMvCdf + t.refContext*3):
		t.mode = nearestmv
	default:
		t.mode = nearmv
	}
	t.pick = 0
	from := -1
	switch t.mode {
	case newmv, newNewmv:
		from = 0
	case nearmv, nearNearmv, nearNewmv, newNearmv:
		from, t.pick = 1, 1
	}
	if from >= 0 {
		for i := from; i < from+2 && t.found > i+1; i++ {
			if !t.flag(drlModeCdf + t.drlContext(i)*3) {
				break
			}
			t.pick = i + 1
		}
	}
	t.assignVectors(compound)
	t.readInterintra(compound)
	t.motion = t.readMotion(compound)
	t.readCompound(compound)
	if t.h.filter != filterSwitchable {
		t.filters = [2]uint8{uint8(t.h.filter), uint8(t.h.filter)}
		return
	}
	t.filters = [2]uint8{}
	if t.needsFilter() {
		t.filters[0] = t.readFilter(0)
		if t.filters[1] = t.filters[0]; t.seq.dualFilter {
			t.filters[1] = t.readFilter(1)
		}
	}
}

func (t *tile) needsFilter() bool {
	if t.skipMode || t.motion == motionWarp {
		return false
	}
	if min(t.w4, t.h4) >= 2 && (t.mode == globalmv || t.mode == globalGlobalmv) {
		return t.h.warps[t.refs[0]].kind == translation ||
			t.mode == globalGlobalmv && t.h.warps[t.refs[1]].kind == translation
	}
	return true
}

func (t *tile) readFilter(direction int) uint8 {
	kind := func(b *block) int {
		if b != nil && (b.refs[0] == t.refs[0] || b.refs[1] == t.refs[0]) {
			return int(b.filters[direction])
		}
		return 3
	}
	context := (direction*2 + toInt(t.refs[1] > intraFrame)) * 4
	above, left := kind(t.above), kind(t.left)
	switch {
	case left == above || above == 3:
		context += left
	case left == 3:
		context += above
	default:
		context += 3
	}
	return uint8(t.symbol(interpFilterCdf+context*4, 3))
}

// readRefs reads which earlier pictures the block is made from (5.11.25).
func (t *tile) readRefs() {
	switch {
	case t.skipMode:
		t.refs = [2]int8{int8(t.h.skipRefs[0]), int8(t.h.skipRefs[1])}
		return
	case t.active(segRef):
		t.refs = [2]int8{int8(t.h.features[t.segment][segRef]), noFrame}
		return
	case t.active(segSkip) || t.active(segGlobal):
		t.refs = [2]int8{lastFrame, noFrame}
		return
	}
	var n [8]int // how often the neighbors use each
	for _, b := range [2]*block{t.above, t.left} {
		if b != nil {
			for _, r := range b.refs {
				if r > intraFrame {
					n[r]++
				}
			}
		}
	}
	more := func(a, b int) int {
		if a < b {
			return 0
		}
		return 1 + toInt(a > b)
	}
	read := func(at, stride, which, a, b int) bool {
		return t.flag(at + (more(a, b)*stride+which)*3)
	}
	early, late := n[lastFrame]+n[last2Frame], n[last3Frame]+n[goldenFrame]
	soon := n[bwdrefFrame] + n[altref2Frame]
	pickOf := func(yes bool, a, b int8) int8 {
		if yes {
			return a
		}
		return b
	}
	if t.h.compound && min(t.w4, t.h4) >= 2 && t.flag(compModeCdf+t.compoundContext()*3) {
		if !t.flag(compRefTypeCdf + t.sidesContext()*3) { // both before, or both after
			at := func(which, a, b int) bool { return read(uniCompRefCdf, 3, which, a, b) }
			if at(0, early+late, soon+n[altrefFrame]) {
				t.refs = [2]int8{bwdrefFrame, altrefFrame}
			} else if !at(1, n[last2Frame], late) {
				t.refs = [2]int8{lastFrame, last2Frame}
			} else if at(2, n[last3Frame], n[goldenFrame]) {
				t.refs = [2]int8{lastFrame, goldenFrame}
			} else {
				t.refs = [2]int8{lastFrame, last3Frame}
			}
			return
		}
		if !read(compRefCdf, 3, 0, early, late) {
			t.refs[0] = pickOf(read(compRefCdf, 3, 1, n[lastFrame], n[last2Frame]), last2Frame, lastFrame)
		} else {
			t.refs[0] = pickOf(read(compRefCdf, 3, 2, n[last3Frame], n[goldenFrame]), goldenFrame, last3Frame)
		}
		if t.refs[1] = altrefFrame; !read(compBwdRefCdf, 2, 0, soon, n[altrefFrame]) {
			t.refs[1] = pickOf(read(compBwdRefCdf, 2, 1, n[bwdrefFrame], n[altref2Frame]), altref2Frame, bwdrefFrame)
		}
		return
	}
	at := func(which, a, b int) bool { return read(singleRefCdf, 6, which-1, a, b) }
	switch {
	case at(1, early+late, soon+n[altrefFrame]):
		if t.refs[0] = altrefFrame; !at(2, soon, n[altrefFrame]) {
			t.refs[0] = pickOf(at(6, n[bwdrefFrame], n[altref2Frame]), altref2Frame, bwdrefFrame)
		}
	case at(3, early, late):
		t.refs[0] = pickOf(at(5, n[last3Frame], n[goldenFrame]), goldenFrame, last3Frame)
	default:
		t.refs[0] = pickOf(at(4, n[lastFrame], n[last2Frame]), last2Frame, lastFrame)
	}
	t.refs[1] = noFrame
}

func isBackward(ref int8) bool { return ref >= bwdrefFrame }

func (t *tile) compoundContext() int {
	a, l := t.above, t.left
	if a == nil {
		a, l = l, a
	}
	if a == nil {
		return 1
	}
	if l == nil {
		if a.single() {
			return toInt(isBackward(a.refs[0]))
		}
		return 3
	}
	switch {
	case a.single() && l.single():
		return toInt(isBackward(a.refs[0])) ^ toInt(isBackward(l.refs[0]))
	case a.single():
		return 2 + toInt(isBackward(a.refs[0]) || a.intra())
	case l.single():
		return 2 + toInt(isBackward(l.refs[0]) || l.intra())
	}
	return 4
}

// sidesContext is for whether two references are on the same side of the frame.
func (t *tile) sidesContext() int {
	a, l := t.above, t.left
	compound := func(b *block) bool { return b != nil && !b.intra() && !b.single() }
	same := func(b *block) bool { return compound(b) && isBackward(b.refs[0]) == isBackward(b.refs[1]) }
	aC, lC, aS, lS := compound(a), compound(l), same(a), same(l)
	if a != nil && l != nil && !a.intra() && !l.intra() {
		together := toInt(isBackward(a.refs[0]) == isBackward(l.refs[0]))
		switch {
		case !aC && !lC:
			return 1 + 2*together
		case !aC && !lS || !lC && !aS:
			return 1
		case !aC || !lC:
			return 3 + together
		case !aS && !lS:
			return 0
		case !aS || !lS:
			return 2
		}
		return 3 + toInt((a.refs[0] == bwdrefFrame) == (l.refs[0] == bwdrefFrame))
	}
	if a != nil && l != nil {
		if aC {
			return 1 + 2*toInt(aS)
		} else if lC {
			return 1 + 2*toInt(lS)
		}
		return 2
	}
	if aC {
		return 4 * toInt(aS)
	} else if lC {
		return 4 * toInt(lS)
	}
	return 2
}

func (t *tile) readInterintra(compound bool) {
	if t.skipMode || !t.seq.interintra || compound || t.size < block8x8 || t.size > block32x32 {
		return
	}
	context := int(sizeGroup[t.size]) - 1
	if !t.flag(interIntraCdf + context*3) {
		return
	}
	t.interintra = [4]int{dcPred, vPred, hPred, smoothPred}[t.symbol(interIntraModeCdf+context*5, 4)]
	t.refs[1] = intraFrame
	if t.wedge = t.flag(wedgeInterIntraCdf + int(t.size)*3); t.wedge {
		t.wedgeIndex, t.wedgeSign = t.symbol(wedgeIndexCdf+int(t.size)*17, 16), 0
	}
}

func (t *tile) readMotion(compound bool) int {
	if t.skipMode || !t.h.switchableMotion || min(t.w4, t.h4) < 2 ||
		!t.h.integerMv && (t.mode == globalmv || t.mode == globalGlobalmv) && t.h.warps[t.refs[0]].kind > translation ||
		compound || t.refs[1] == intraFrame || !t.overlappable() {
		return motionSimple
	}
	t.findSamples()
	if t.h.integerMv || t.sampled == 0 || !t.h.localWarp || t.scales[t.refs[0]].scaled {
		return toInt(t.flag(useObmcCdf + int(t.size)*3))
	}
	return t.symbol(motionModeCdf+int(t.size)*4, 3)
}

func (t *tile) readCompound(compound bool) {
	t.groupIdx, t.idx = 0, 1
	if t.skipMode || !compound {
		if t.interintra >= 0 {
			if t.compoundKind = compoundIntra; t.wedge {
				t.compoundKind = compoundWedge
			}
		}
		return
	}
	context := func(value func(b *block) uint8, alt int) int {
		n := 0
		for _, b := range [2]*block{t.above, t.left} {
			if b == nil {
				continue
			}
			if !b.single() {
				n += int(value(b))
			} else if b.refs[0] == altrefFrame {
				n += alt
			}
		}
		return n
	}
	if t.seq.masked {
		c := min(5, context(func(b *block) uint8 { return b.groupIdx }, 3))
		t.groupIdx = uint8(toInt(t.flag(compGroupIdxCdf + c*3)))
	}
	if t.groupIdx == 0 {
		if t.seq.jointComp {
			c := context(func(b *block) uint8 { return b.idx }, 1)
			away := func(ref int8) int { return abs(t.seq.distance(t.h.hints[ref], t.h.orderHint)) }
			if away(t.refs[0]) == away(t.refs[1]) {
				c += 3
			}
			if !t.flag(compoundIdxCdf + c*3) {
				t.idx, t.compoundKind = 0, compoundDistance
			}
		}
		return
	}
	t.compoundKind = compoundDiffwtd
	if wedgeBits[t.size] > 0 && !t.flag(compoundTypeCdf+int(t.size)*3) {
		t.compoundKind = compoundWedge
		t.wedgeIndex = t.symbol(wedgeIndexCdf+int(t.size)*17, 16)
		t.wedgeSign = t.literal(1)
		return
	}
	t.maskInverse = t.literal(1) == 1
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
