package vp8

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// How a macroblock is predicted: the first four from its neighbours, whole; then by parts;
// then from another frame.
const (
	average = iota
	vertical
	horizontal
	gradient
	byParts
	zero
	nearest
	near
	explicit
	split
)

// How a 4x4 part is predicted from its neighbours.
const (
	partAverage = iota
	partGradient
	partVertical
	partHorizontal
	partDownLeft
	partDownRight
	partVerticalRight
	partVerticalLeft
	partHorizontalDown
	partHorizontalUp
)

var (
	keyLumaTree  = []int8{-byParts, 2, 4, 6, -average, -vertical, -horizontal, -gradient}
	lumaTree     = []int8{-average, 2, 4, 6, -vertical, -horizontal, -gradient, -byParts}
	chromaTree   = []int8{-average, 2, -vertical, 4, -horizontal, -gradient}
	partTree     = []int8{-partAverage, 2, -partGradient, 4, -partVertical, 6, 8, 12, -partHorizontal, 10, -partDownRight, -partVerticalRight, -partDownLeft, 14, -partVerticalLeft, 16, -partHorizontalDown, -partHorizontalUp}
	segmentTree  = []int8{2, 4, 0, -1, -2, -3}
	interTree    = []int8{-zero, 2, -nearest, 4, -near, 6, -explicit, -split}
	layoutTree   = []int8{-3, 2, -2, 4, 0, -1}
	movedTree    = []int8{-moveLeft, 2, -moveAbove, 4, -moveZero, -moveNew}
	distanceTree = []int8{2, 8, 4, 6, 0, -1, -2, -3, 10, 12, -4, -5, -6, -7}

	keyLuma   = []uint8{145, 156, 163, 128}
	keyChroma = []uint8{142, 114, 183}
	partUsual = []uint8{120, 90, 79, 133, 87, 85, 80, 111, 151}
	layouts   = []uint8{110, 111, 150}
)

// Where a part of a macroblock takes its motion from.
const (
	moveLeft = iota
	moveAbove
	moveZero
	moveNew
)

// wholeParts is the 4x4 mode that a macroblock's own counts as, to those next to it.
var wholeParts = [4]uint8{partAverage, partVertical, partHorizontal, partGradient}

// interChances are the probabilities of the ways to code motion, by how much the neighbours
// speak for each.
var interChances = [6][4]uint8{
	{7, 1, 1, 143}, {14, 18, 14, 107}, {135, 64, 57, 68}, {60, 56, 128, 65}, {159, 134, 128, 34}, {234, 188, 128, 28},
}

var movedChances = [5][3]uint8{{147, 136, 18}, {106, 145, 1}, {179, 121, 1}, {223, 1, 34}, {208, 1, 1}}

// pieces are the pieces a split macroblock may be in, as the 4x4 parts in each.
var pieces = [4][]uint16{
	{0x00ff, 0xff00},
	{0x3333, 0xcccc},
	{0x0033, 0x00cc, 0x3300, 0xcc00},
	{1, 2, 4, 8, 1 << 4, 1 << 5, 1 << 6, 1 << 7, 1 << 8, 1 << 9, 1 << 10, 1 << 11, 1 << 12, 1 << 13, 1 << 14, 1 << 15},
}

// motion is how far away a prediction is taken from, in quarters of a sample.
type motion struct{ y, x int32 }

type macroblock struct {
	mode, chroma, ref, segment uint8
	// inner is whether the edges between its parts are smoothed too.
	inner  bool
	motion motion // the last part's, when split
	parts  [16]motion
}

// moved is the motion of one of its parts.
func (m *macroblock) moved(part int) motion {
	if m.mode == split {
		return m.parts[part]
	}
	return m.motion
}

// mode reads how a macroblock is predicted, and returns whether it has no coefficients.
func (d *decoder) mode(m *macroblock, at, x, y int) (empty bool) {
	b := &d.modes
	if d.updateMap {
		m.segment = uint8(b.Tree(segmentTree, d.mapChances[:]))
	} else if d.key {
		m.segment = 0
	}
	if d.skips {
		empty = b.Read(d.skip) != 0
	}
	m.ref, m.motion = intra, motion{}
	switch {
	case d.key:
		m.mode = uint8(b.Tree(keyLumaTree, keyLuma))
		above := d.aboveParts[4*x:][:4]
		if m.mode == byParts {
			for i := range d.parts {
				part := uint8(b.Tree(partTree, keyParts[above[i&3]][d.leftParts[i>>2]][:]))
				d.parts[i], above[i&3], d.leftParts[i>>2] = part, part, part
			}
		} else {
			part := wholeParts[m.mode]
			for i := range above {
				above[i], d.leftParts[i] = part, part
			}
		}
		m.chroma = uint8(b.Tree(chromaTree, keyChroma))
	case b.Read(d.moving) == 0:
		m.mode = uint8(b.Tree(lumaTree, d.luma[:]))
		if m.mode == byParts {
			for i := range d.parts {
				d.parts[i] = uint8(b.Tree(partTree, partUsual))
			}
		}
		m.chroma = uint8(b.Tree(chromaTree, d.chroma[:]))
	default:
		m.ref = last
		if b.Read(d.older) != 0 {
			m.ref = golden + uint8(b.Read(d.altered))
		}
		d.movement(b, m, at, x, y)
	}
	return empty
}

// movement reads the motion of a macroblock (16.3).
func (d *decoder) movement(b *bitstream.Boolean, m *macroblock, at, x, y int) {
	above, left := &d.blocks[at-d.stride], &d.blocks[at-1]
	corner := &d.blocks[at-d.stride-1]
	// Up to three motions that differ, after none at all, and how much speaks for each.
	var found [4]motion
	var votes [4]int
	n := 0
	for i, near := range [3]*macroblock{above, left, corner} {
		if near.ref == intra {
			continue
		}
		weight := 2 - i>>1
		v := near.motion
		if v == (motion{}) {
			votes[0] += weight
			continue
		}
		if d.flipped[near.ref] != d.flipped[m.ref] {
			v = motion{-v.y, -v.x}
		}
		if n == 0 || v != found[n] {
			n++
			found[n] = v
		}
		votes[n] += weight
	}
	if votes[3] > 0 && found[3] == found[1] {
		votes[1]++
	}
	votes[3] = 0
	for i, near := range [3]*macroblock{above, left, corner} {
		if near.mode == split {
			votes[3] += 2 - i>>1
		}
	}
	if votes[2] > votes[1] {
		votes[1], votes[2] = votes[2], votes[1]
		found[1], found[2] = found[2], found[1]
	}
	if votes[1] >= votes[0] {
		found[0] = found[1]
	}
	inside := func(v motion) motion {
		return motion{
			min(max(v.y, int32(-64*(y+1))), int32(64*(d.down-y))),
			min(max(v.x, int32(-64*(x+1))), int32(64*(d.across-x))),
		}
	}
	best := inside(found[0])
	var p [4]uint8
	for i := range p {
		p[i] = interChances[votes[i]][i]
	}
	m.mode = uint8(b.Tree(interTree, p[:]))
	switch m.mode {
	case nearest:
		m.motion = inside(found[1])
	case near:
		m.motion = inside(found[2])
	case explicit:
		m.motion = d.farther(b, best)
	case split:
		for _, piece := range pieces[b.Tree(layoutTree, layouts)] {
			first := 0
			for piece>>first&1 == 0 {
				first++
			}
			var l, a motion
			if first&3 > 0 {
				l = m.parts[first-1]
			} else {
				l = left.moved(first + 3)
			}
			if first > 3 {
				a = m.parts[first-4]
			} else {
				a = above.moved(first + 12)
			}
			context := 0
			switch {
			case l == a && l == motion{}:
				context = 4
			case l == a:
				context = 3
			case a == motion{}:
				context = 2
			case l == motion{}:
				context = 1
			}
			var v motion
			switch b.Tree(movedTree, movedChances[context][:]) {
			case moveLeft:
				v = l
			case moveAbove:
				v = a
			case moveNew:
				v = d.farther(b, best)
			}
			for i := first; i < 16; i++ {
				if piece>>i&1 != 0 {
					m.parts[i] = v
				}
			}
		}
		m.motion = m.parts[15]
	}
}

// farther reads a motion given as its distance from another (17).
func (d *decoder) farther(b *bitstream.Boolean, from motion) motion {
	y := distance(b, &d.motion[0])
	return motion{from.y + y, from.x + distance(b, &d.motion[1])}
}

func distance(b *bitstream.Boolean, p *[19]uint8) int32 {
	const sign, short, long = 1, 2, 9
	v := 0
	if b.Read(p[0]) != 0 {
		for i := range 3 {
			v += b.Read(p[long+i]) << i
		}
		for i := 9; i > 3; i-- {
			v += b.Read(p[long+i]) << i
		}
		// Below 16 it must have the bit for 8, or it would have been coded as short.
		if v < 16 || b.Read(p[long+3]) != 0 {
			v += 8
		}
	} else {
		v = b.Tree(distanceTree, p[short:long])
	}
	if v != 0 && b.Read(p[sign]) != 0 {
		v = -v
	}
	return int32(v)
}
