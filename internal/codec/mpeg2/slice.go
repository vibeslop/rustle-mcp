package mpeg2

import (
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

var errSlice = mpeg.Damaged("MPEG-2 slice")

// slice decodes a run of macroblocks in one row; code is the row, from 1.
func (d *decoder) slice(code int) error {
	r, s, p := &d.r, &d.seq, &d.pic
	row := code - 1
	if s.height > 2800 {
		row += int(r.U(3)) << 7
	}
	if row >= d.mbHigh {
		return errSlice
	}
	d.readScale()
	for r.Flag() {
		r.U(8)
	}
	d.reset()
	d.pmv = [2][2][2]int{}
	at := row*s.wide - 1
	for first := true; ; first = false {
		step := 0
		for {
			v, ok := incrementCodes.Next(r)
			if !ok {
				if first {
					return errSlice
				}
				return nil
			}
			if v == 35 && s.old {
				continue
			}
			if v == 34 {
				step += 33
				continue
			}
			step += v
			break
		}
		if at+step >= s.wide*d.mbHigh {
			return errSlice
		}
		if first {
			at += step
		} else {
			for ; step > 1; step-- {
				at++
				d.reset()
				if p.kind == pictureP {
					d.pmv = [2][2][2]int{}
					d.last = forward
				} else if p.kind == pictureI || d.last&(forward|backward) == 0 {
					return errSlice
				}
				d.still(at, d.last)
			}
			at++
		}
		if err := d.macroblock(at); err != nil {
			return err
		}
		if r.Over() {
			return errSlice
		}
		// A slice ends in 23 zeros, the next start code.
		if r.Peek()>>9 == 0 {
			return nil
		}
	}
}

func (d *decoder) readScale() {
	v := d.r.U(5)
	if d.pic.steps {
		d.scale = scales[v]
	} else {
		d.scale = int32(v) * 2
	}
}

// reset makes the next intra block's first coefficient count from the middle.
func (d *decoder) reset() {
	v := int32(128) << d.pic.precision
	d.dc = [3]int32{v, v, v}
}

// still predicts a macroblock that comes without motion of its own.
func (d *decoder) still(at, kind int) {
	motion := frameMotion
	if d.pic.structure != wholeFrame {
		motion = fieldMotion
		d.selected[0] = [2]int{d.pic.structure - topField, d.pic.structure - topField}
	}
	d.done[at] = true
	d.predict(at, kind, motion)
}

func (d *decoder) macroblock(at int) error {
	r, p, s := &d.r, &d.pic, &d.seq
	kind, ok := kindCodes[p.kind].Next(r)
	if !ok {
		return errSlice
	}
	whole := p.structure == wholeFrame
	motion := fieldMotion
	if whole {
		motion = frameMotion
	}
	if kind&(forward|backward) != 0 && !(whole && p.frameOnly) {
		if motion = int(r.U(2)); motion == 0 {
			return errSlice
		}
	}
	apart := whole && !p.frameOnly && kind&(intra|coded) != 0 && r.Flag() // dct_type
	if kind&newScale != 0 {
		d.readScale()
	}
	hidden := kind&intra != 0 && p.concealed
	if kind&forward != 0 || hidden {
		if err := d.vectors(0, motion); err != nil {
			return err
		}
	}
	if kind&backward != 0 {
		if err := d.vectors(1, motion); err != nil {
			return err
		}
	}
	if hidden {
		r.Flag()
	}
	pattern := 0
	blocks := [4]int{0, 6, 8, 12}[s.chroma]
	if kind&coded != 0 {
		v, ok := patternCodes.Next(r)
		if !ok {
			return errSlice
		}
		pattern = v << (blocks - 6)
		if blocks > 6 {
			pattern |= int(r.U(blocks - 6))
		}
	}
	d.last = kind
	d.done[at] = true
	if kind&intra != 0 {
		if !p.concealed {
			d.pmv = [2][2][2]int{}
		}
		pattern = 1<<blocks - 1
	} else {
		d.reset()
		if kind&(forward|backward) == 0 {
			d.pmv = [2][2][2]int{}
			d.last = forward
			d.still(at, forward)
		} else {
			d.predict(at, kind, motion)
		}
	}
	x, y := at%s.wide, at/s.wide
	for b := range blocks {
		if pattern>>(blocks-1-b)&1 == 0 {
			continue
		}
		plane := 0
		if b >= 4 {
			plane = 1 + b&1
		}
		if err := d.coefficients(plane, kind&intra != 0); err != nil {
			d.block = [64]int32{}
			return err
		}
		to := &d.views[plane]
		w, h := 16, 16
		bx, by := b&1, b>>1
		if plane > 0 {
			w, h = to.Width/s.wide, to.Height/d.mbHigh
			bx, by = (b-4)>>2, (b-4)>>1&1
			if s.chroma == 1 {
				bx, by = 0, 0
			}
		}
		offset, stride := y*h*to.Stride+x*w+bx*8, to.Stride
		if apart && h == 16 {
			offset, stride = offset+by*stride, stride*2
		} else {
			offset += by * 8 * stride
		}
		mpeg.Put(to.Data[offset:], stride, &d.block, kind&intra == 0)
	}
	return nil
}

// coefficients reads a block and multiplies it by its weights.
func (d *decoder) coefficients(plane int, inside bool) error {
	r, p, c := &d.r, &d.pic, &d.block
	scan := &scans[p.scan]
	codes, set, i := levelCodes[0], 1, 0
	old := d.seq.old
	sum := int32(0)
	if inside {
		size, ok := sizeCodes[min(plane, 1)].Next(r)
		if !ok {
			return errSlice
		}
		if size > 0 {
			v := int32(r.U(size))
			if v>>(size-1) == 0 {
				v += 1 - 1<<size
			}
			d.dc[plane] += v
		}
		c[0] = d.dc[plane] << (3 - p.precision)
		sum = c[0]
		set, i = 0, 1
		if p.otherLevels {
			codes = levelCodes[1]
		}
	} else if r.Peek()>>31 == 1 { // A first 1 has a shorter code: no block ends there.
		v := 3 * int32(d.weight(1, plane)[0]) * d.scale / 32
		if old && v&1 == 0 && v > 0 {
			v--
		}
		if r.U(2)&1 == 1 {
			v = -v
		}
		c[0], sum, i = v, v, 1
	}
	if plane > 0 {
		set += 2
	}
	weights := &d.seq.weights[set]
	for {
		v, ok := codes.Next(r)
		if !ok {
			return errSlice
		}
		if v == ending {
			break
		}
		var level int32
		negative := false
		if v == escape {
			i += int(r.U(6))
			if old {
				level = int32(int8(r.U(8)))
				if level == 0 {
					level = int32(r.U(8))
				} else if level == -128 {
					level = int32(r.U(8)) - 256
				}
			} else {
				level = int32(r.U(12)<<20) >> 20
			}
			if negative = level < 0; negative {
				level = -level
			}
		} else {
			i += v >> 8
			level = int32(v & 255)
			negative = r.Flag()
		}
		if i > 63 {
			return errSlice
		}
		at := scan[i]
		if inside {
			level = level * int32(weights[at]) * d.scale >> 4
		} else {
			level = (2*level + 1) * int32(weights[at]) * d.scale >> 5
		}
		if old && level&1 == 0 && level > 0 {
			level--
		}
		if level = min(level, 2047); negative {
			level = -level
		}
		sum += level
		c[at] = level
		i++
	}
	// Coefficients that add up to an even number make transforms round differently; the last
	// one's lowest bit is turned over to keep them alike (7.4.4).
	if !old && sum&1 == 0 {
		c[63] ^= 1
	}
	return nil
}

func (d *decoder) weight(set, plane int) *[64]uint8 {
	if plane > 0 {
		set += 2
	}
	return &d.seq.weights[set]
}

// vectors reads the motion of one direction (6.2.5.2).
func (d *decoder) vectors(way, motion int) error {
	r := &d.r
	whole := d.pic.structure == wholeFrame
	fields := motion != frameMotion || !whole
	count := 1
	if motion == fieldMotion && whole || motion == frameMotion && !whole {
		count = 2
	}
	for i := range count {
		if fields && motion != dualPrime {
			d.selected[i][way] = int(r.U(1))
		}
		for t := range 2 {
			v, ok := motionCodes.Next(r)
			if !ok {
				return errSlice
			}
			reach := d.pic.reach[way][t] - 1
			if reach < 0 || reach > 8 {
				return errSlice
			}
			if reach > 0 && v != 0 {
				rest := int(r.U(reach))
				if v > 0 {
					v = (v-1)<<reach + rest + 1
				} else {
					v = (v+1)<<reach - rest - 1
				}
			}
			if motion == dualPrime {
				d.delta[t] = 0
				if r.Flag() {
					d.delta[t] = 1 - 2*int(r.U(1))
				}
			}
			pmv := &d.pmv[i][way][t]
			half := fields && whole && t == 1
			was := *pmv
			if half {
				was >>= 1
			}
			// It wraps around at the end of its range.
			v += was
			if span := 32 << reach; v < -span/2 {
				v += span
			} else if v >= span/2 {
				v -= span
			}
			if *pmv = v; half {
				*pmv = v * 2
			}
		}
	}
	if count == 1 {
		d.pmv[1][way] = d.pmv[0][way]
	}
	return nil
}

// predict fills a macroblock from other frames (7.6).
func (d *decoder) predict(at, kind, motion int) {
	x, y := at%d.seq.wide*16, at/d.seq.wide*16
	mean := false
	whole := d.pic.structure == wholeFrame
	for way := range 2 {
		if kind&(forward<<way) == 0 {
			continue
		}
		from := d.after
		if d.pic.kind == pictureB && way == 0 && d.before != nil {
			from = d.before
		}
		if from == nil {
			from = d.current
		}
		v := d.pmv[0][way]
		if d.pic.fullPel[way] {
			v = [2]int{v[0] * 2, v[1] * 2}
		}
		// field is one of the fields of the frame referred to. A frame's second field can
		// refer to its first.
		field := func(parity int) *mpeg.Frame {
			if !whole && d.pic.kind == pictureP && d.fields == wholeFrame && parity != d.pic.structure-topField {
				return d.current
			}
			return from
		}
		opposite := func(v [2]int, times, shift int) [2]int {
			half := func(v int) int { return (v*times + b2i(v > 0)) >> 1 }
			return [2]int{half(v[0]) + d.delta[0], half(v[1]) + d.delta[1] + shift}
		}
		switch {
		case whole && motion == frameMotion:
			d.move(d.views, from.Planes, x, y, 16, v, mean)
		case whole && motion == fieldMotion:
			for i := range 2 {
				v := d.pmv[i][way]
				d.move(fieldOf(d.views, i), fieldOf(from.Planes, d.selected[i][way]), x, y/2, 8, [2]int{v[0], v[1] >> 1}, mean)
			}
		case whole:
			v[1] >>= 1
			// How many fields lie between a field and the one of the other parity it takes from.
			times := [2]int{1, 3}
			if !d.pic.topFirst {
				times = [2]int{3, 1}
			}
			for i := range 2 {
				to := fieldOf(d.views, i)
				d.move(to, fieldOf(from.Planes, i), x, y/2, 8, v, false)
				d.move(to, fieldOf(from.Planes, 1-i), x, y/2, 8, opposite(v, times[i], 2*i-1), true)
			}
		case motion == fieldMotion:
			parity := d.selected[0][way]
			d.move(d.views, fieldOf(field(parity).Planes, parity), x, y, 16, v, mean)
		case motion == frameMotion: // two halves
			for i := range 2 {
				parity := d.selected[i][way]
				d.move(d.views, fieldOf(field(parity).Planes, parity), x, y+8*i, 8, d.pmv[i][way], mean)
			}
		default:
			parity := d.pic.structure - topField
			d.move(d.views, fieldOf(field(parity).Planes, parity), x, y, 16, v, false)
			d.move(d.views, fieldOf(field(1-parity).Planes, 1-parity), x, y, 16, opposite(v, 1, 2*parity-1), true)
		}
		mean = true
	}
}

func fieldOf(planes [3]mpeg.Plane, parity int) [3]mpeg.Plane {
	for i := range planes {
		planes[i] = planes[i].Field(parity)
	}
	return planes
}

// move predicts a block 16 wide and h high at (x, y), in all three planes.
func (d *decoder) move(to, from [3]mpeg.Plane, x, y, h int, v [2]int, mean bool) {
	mpeg.Predict(to[0].Data[y*to[0].Stride+x:], to[0].Stride, &from[0], 2*x+v[0], 2*y+v[1], 16, h, false, mean)
	w := 16
	if d.seq.chroma < 3 {
		x, w, v[0] = x/2, 8, v[0]/2
	}
	if d.seq.chroma < 2 {
		y, h, v[1] = y/2, h/2, v[1]/2
	}
	for i := 1; i < 3; i++ {
		mpeg.Predict(to[i].Data[y*to[i].Stride+x:], to[i].Stride, &from[i], 2*x+v[0], 2*y+v[1], w, h, false, mean)
	}
}
