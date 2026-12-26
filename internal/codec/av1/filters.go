package av1

import (
	"math/bits"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// smooth takes a decoded frame through the filters of 7.14 to 7.17.
func (d *job) smooth() (err error) {
	h, f := d.h, d.cur
	defer codec.Rescue(&err)
	if h.level[0]|h.level[1] != 0 {
		var levels [8][8][2][4]uint8
		for segment := range levels {
			for ref := range levels[segment] {
				for moving := range 2 {
					for i := range 4 {
						levels[segment][ref][moving][i] = uint8(h.levelOf(segment, ref, moving, i, 0))
					}
				}
			}
		}
		for pass := range 2 {
			spread((h.miRows+15)>>4, func(i int) {
				for p := range d.seq.count {
					if p == 0 || h.level[1+p] != 0 {
						d.deblock(p, pass, i*16, min(i*16+16, h.miRows), &levels)
					}
				}
			})
		}
	}
	restores := h.restore != [3]int{}
	if restores {
		d.keepStripes()
	}
	if h.cdef && d.strong() {
		d.curves.ready(d.seq.depth, h.cdefDamping)
		d.keepSquares()
		spread((h.miRows+15)>>4, func(i int) {
			s := bands.Get().(*band)
			defer bands.Put(s)
			d.derings(s, i)
		})
	}
	if h.upscaled != h.width {
		narrow := f.raster
		f.raster = d.pool.get(h.upscaled, h.height, &d.seq.layout)
		for p := range d.seq.count {
			_, subY := d.seq.sub(p)
			rows := (h.height + subY) >> subY
			spread((rows+63)>>6, func(i int) {
				for y := i * 64; y < min(i*64+64, rows); y++ {
					d.upscale(p, f.planes[p][y*f.strides[p]:], narrow.planes[p][y*narrow.strides[p]:])
				}
			})
		}
		d.pool.put(narrow)
	}
	if restores {
		spread((h.height+8+63)>>6, func(i int) {
			s := boxesPool.Get().(*boxes)
			defer boxesPool.Put(s)
			d.restore(s, i)
		})
	}
	return nil
}

// spread does n things on all processors.
func spread(n int, do func(i int)) {
	var failed atomic.Pointer[error]
	together(min(n, runtime.GOMAXPROCS(0)), func(_ int, next *atomic.Int32) {
		var err error
		defer func() {
			if err != nil {
				failed.Store(&err)
			}
		}()
		defer codec.Rescue(&err)
		for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
			do(i)
		}
	})
	if err := failed.Load(); err != nil {
		panic(*err)
	}
}

// levelOf is how strongly the edges of a block are filtered (7.14.5).
func (h *header) levelOf(segment, ref, moving, i, delta int) int {
	level := max(0, min(h.level[i]+delta, 63))
	if h.segments && h.featuresOn[segment][segAltLF+i] {
		level = max(0, min(level+int(h.features[segment][segAltLF+i]), 63))
	}
	if h.deltasOn {
		shift := level >> 5
		level += int(h.refDeltas[ref]) << shift
		if ref != intraFrame {
			level += int(h.modeDeltas[moving]) << shift
		}
		level = max(0, min(level, 63))
	}
	return level
}

// deblock filters the vertical (pass 0) or horizontal edges of some rows (7.14). Edges of the
// same direction never touch the same samples.
func (d *job) deblock(plane, pass, from, to int, levels *[8][8][2][4]uint8) {
	h := d.h
	subX, subY := d.seq.sub(plane)
	stride := d.cur.strides[plane]
	samples := d.cur.planes[plane]
	cols := h.miCols >> subX
	seen := min(cols, (h.width+4<<subX-1)>>(2+subX))
	which := plane + 1
	if plane == 0 {
		which = pass
	}
	level := func(b *block) int {
		moving := toInt(b.mode >= nearestmv && b.mode != globalmv && b.mode != globalGlobalmv)
		if h.deltaLF {
			delta := b.deltaLF[0]
			if h.deltaMulti {
				delta = b.deltaLF[which]
			}
			return h.levelOf(int(b.segment), int(b.refs[0]), moving, which, int(delta))
		}
		return int(levels[b.segment][b.refs[0]][moving][which])
	}
	step, along, back := 1, stride, 1
	size := &txWidthLog2
	backBlock := 1 << subX
	if pass == 1 {
		step, along, back = stride, 1, cols
		size = &txHeightLog2
		backBlock = h.miCols << subY
	}
	shift := d.seq.depth - 8
	for row := from >> subY; row < to>>subY; row++ {
		if row<<(2+subY) >= h.height || pass == 1 && row == 0 {
			continue
		}
		txs := d.filterTx[plane]
		blocks := d.grid[(row<<subY|subY)*h.miCols:]
		for col := 0; col < seen; {
			at := row*cols + col
			tx := txs[at]
			here := col
			units := 1 << (txWidthLog2[tx] - 2)
			col += units - col&(units-1)
			if pass == 0 {
				if here == 0 || here&(units-1) != 0 {
					continue
				}
			} else if row&(1<<(txHeightLog2[tx]-2)-1) != 0 {
				continue
			}
			end := here + 1
			if pass == 1 {
				end = min(col, seen)
			}
			for ; here < end; here++ {
				spot := here<<subX | subX
				b := blocks[spot]
				var before *block
				if pass == 0 {
					before = blocks[spot-backBlock]
				} else {
					before = d.grid[(row<<subY|subY)*h.miCols+spot-backBlock]
				}
				if b == before && b.skip && !b.intra() {
					continue
				}
				strength := level(b)
				if strength == 0 {
					if strength = level(before); strength == 0 {
						continue
					}
				}
				reach := min(size[tx], size[txs[row*cols+here-back]])
				limit := strength
				if h.sharpness > 4 {
					limit >>= 2
				} else if h.sharpness > 0 {
					limit >>= 1
				}
				if h.sharpness > 0 {
					limit = min(limit, 9-h.sharpness)
				}
				limit = max(limit, 1)
				edge(samples, (row*stride+here)*4, step, along, int(reach), plane > 0,
					int32(limit)<<shift, int32(2*(strength+2)+limit)<<shift, int32(strength>>4)<<shift, d.seq.depth)
			}
		}
	}
}

// edge filters four samples along an edge between transforms of at least 1<<reach samples.
func edge(s []uint16, at, step, along, reach int, chroma bool, limit, both, high int32, depth int) {
	near := func(a, b, most int32) bool { d := a - b; return max(d, -d) <= most }
	flat := int32(1) << (depth - 8)
	for i := range 4 {
		at := at + i*along
		p1, p0, q0, q1 := int32(s[at-2*step]), int32(s[at-step]), int32(s[at]), int32(s[at+step])
		if !near(p1, p0, limit) || !near(q1, q0, limit) {
			continue
		}
		d0, d1 := p0-q0, p1-q1
		if max(d0, -d0)*2+max(d1, -d1)/2 > both {
			continue
		}
		if reach > 2 {
			p2, q2 := int32(s[at-3*step]), int32(s[at+2*step])
			if !near(p2, p1, limit) || !near(q2, q1, limit) {
				continue
			}
			smooth := near(p1, p0, flat) && near(q1, q0, flat) && near(p2, p0, flat) && near(q2, q0, flat)
			if chroma {
				if smooth {
					s[at-2*step] = uint16((3*p2 + 2*p1 + 2*p0 + q0 + 4) >> 3)
					s[at-step] = uint16((p2 + 2*p1 + 2*p0 + 2*q0 + q1 + 4) >> 3)
					s[at] = uint16((p1 + 2*p0 + 2*q0 + 2*q1 + q2 + 4) >> 3)
					s[at+step] = uint16((p0 + 2*q0 + 2*q1 + 3*q2 + 4) >> 3)
					continue
				}
			} else {
				p3, q3 := int32(s[at-4*step]), int32(s[at+3*step])
				if !near(p3, p2, limit) || !near(q3, q2, limit) {
					continue
				}
				if smooth && near(p3, p0, flat) && near(q3, q0, flat) {
					if reach > 3 {
						p4, p5, p6 := int32(s[at-5*step]), int32(s[at-6*step]), int32(s[at-7*step])
						q4, q5, q6 := int32(s[at+4*step]), int32(s[at+5*step]), int32(s[at+6*step])
						if near(p4, p0, flat) && near(p5, p0, flat) && near(p6, p0, flat) &&
							near(q4, q0, flat) && near(q5, q0, flat) && near(q6, q0, flat) {
							s[at-6*step] = uint16((7*p6 + 2*p5 + 2*p4 + p3 + p2 + p1 + p0 + q0 + 8) >> 4)
							s[at-5*step] = uint16((5*p6 + 2*p5 + 2*p4 + 2*p3 + p2 + p1 + p0 + q0 + q1 + 8) >> 4)
							s[at-4*step] = uint16((4*p6 + p5 + 2*p4 + 2*p3 + 2*p2 + p1 + p0 + q0 + q1 + q2 + 8) >> 4)
							s[at-3*step] = uint16((3*p6 + p5 + p4 + 2*p3 + 2*p2 + 2*p1 + p0 + q0 + q1 + q2 + q3 + 8) >> 4)
							s[at-2*step] = uint16((2*p6 + p5 + p4 + p3 + 2*p2 + 2*p1 + 2*p0 + q0 + q1 + q2 + q3 + q4 + 8) >> 4)
							s[at-step] = uint16((p6 + p5 + p4 + p3 + p2 + 2*p1 + 2*p0 + 2*q0 + q1 + q2 + q3 + q4 + q5 + 8) >> 4)
							s[at] = uint16((p5 + p4 + p3 + p2 + p1 + 2*p0 + 2*q0 + 2*q1 + q2 + q3 + q4 + q5 + q6 + 8) >> 4)
							s[at+step] = uint16((p4 + p3 + p2 + p1 + p0 + 2*q0 + 2*q1 + 2*q2 + q3 + q4 + q5 + 2*q6 + 8) >> 4)
							s[at+2*step] = uint16((p3 + p2 + p1 + p0 + q0 + 2*q1 + 2*q2 + 2*q3 + q4 + q5 + 3*q6 + 8) >> 4)
							s[at+3*step] = uint16((p2 + p1 + p0 + q0 + q1 + 2*q2 + 2*q3 + 2*q4 + q5 + 4*q6 + 8) >> 4)
							s[at+4*step] = uint16((p1 + p0 + q0 + q1 + q2 + 2*q3 + 2*q4 + 2*q5 + 5*q6 + 8) >> 4)
							s[at+5*step] = uint16((p0 + q0 + q1 + q2 + q3 + 2*q4 + 2*q5 + 7*q6 + 8) >> 4)
							continue
						}
					}
					s[at-3*step] = uint16((3*p3 + 2*p2 + p1 + p0 + q0 + 4) >> 3)
					s[at-2*step] = uint16((2*p3 + p2 + 2*p1 + p0 + q0 + q1 + 4) >> 3)
					s[at-step] = uint16((p3 + p2 + p1 + 2*p0 + q0 + q1 + q2 + 4) >> 3)
					s[at] = uint16((p2 + p1 + p0 + 2*q0 + q1 + q2 + q3 + 4) >> 3)
					s[at+step] = uint16((p1 + p0 + q0 + 2*q1 + q2 + 2*q3 + 4) >> 3)
					s[at+2*step] = uint16((p0 + q0 + q1 + 2*q2 + 3*q3 + 4) >> 3)
					continue
				}
			}
		}
		half := int32(128) << (depth - 8)
		clamp := func(v int32) int32 { return max(-half, min(v, half-1)) }
		sharp := !near(p1, p0, high) || !near(q1, q0, high)
		f := int32(0)
		if sharp {
			f = clamp(d1)
		}
		f = clamp(f - 3*d0)
		f1, f2 := clamp(f+4)>>3, clamp(f+3)>>3
		s[at] = uint16(clamp(q0-half-f1) + half)
		s[at-step] = uint16(clamp(p0-half+f2) + half)
		if !sharp {
			f = (f1 + 1) >> 1
			s[at+step] = uint16(clamp(q1-half-f) + half)
			s[at-2*step] = uint16(clamp(p1-half+f) + half)
		}
	}
}

// CDEF, the filter against ringing (7.15).

// curves are how much a neighbor's difference counts, by strength: more the larger it is, up
// to a point. Differences of up to 10 bits are looked up by their lowest 11.
type curves struct {
	depth, damping int
	luma, chroma   []*[2048]int8
}

func constrain(diff, strength, damping int) int {
	if strength == 0 {
		return 0
	}
	size := abs(diff)
	v := max(0, min(size, strength-size>>max(0, damping-floorLog2(strength))))
	if diff < 0 {
		return -v
	}
	return v
}

func (c *curves) ready(depth, damping int) {
	if c.depth == depth && c.damping == damping || depth > 10 {
		return
	}
	c.depth, c.damping = depth, damping
	count := 15<<(depth-8) + 1
	c.luma, c.chroma = make([]*[2048]int8, count), make([]*[2048]int8, count)
	for strength := range count {
		for k, to := range [2][]*[2048]int8{c.luma, c.chroma} {
			curve := new([2048]int8)
			for i := range curve {
				curve[i] = int8(constrain(i-i>>10<<11, strength, damping+depth-8-k))
			}
			to[strength] = curve
		}
	}
}

// strong is whether any of the frame's strengths does anything.
func (d *job) strong() bool {
	for i := range 1 << d.h.cdefBits {
		if d.h.cdefY[i] != [2]int{} || d.h.cdefUV[i] != [2]int{} {
			return true
		}
	}
	return false
}

// The filter works in place, from a copy of a row of squares. The two rows on either side of
// the line between two rows of squares are kept from before either is filtered.
const keptRows = 2

type band [3][]uint16

var bands = sync.Pool{New: func() any { return new(band) }}

func (d *job) keepSquares() {
	h, f := d.h, d.cur
	lines := (h.miRows - 1) >> 4
	for p := range d.seq.count {
		_, subY := d.seq.sub(p)
		stride := f.strides[p]
		d.squares[p] = sized(d.squares[p], lines*2*keptRows*stride)
		for i := range lines {
			at := ((i+1)*64>>subY - keptRows) * stride
			copy(d.squares[p][i*2*keptRows*stride:][:2*keptRows*stride], f.planes[p][at:])
		}
	}
}

// derings filters a row of 64x64 squares.
func (d *job) derings(from *band, square int) {
	h, f := d.h, d.cur
	top, last := square*16, min(square*16+16, h.miRows)
	index := d.cdefIndex[square*d.cdefStride:][:d.cdefStride]
	if !slices.ContainsFunc(index, func(i int8) bool { return i >= 0 }) {
		return
	}
	for p := range d.seq.count {
		_, subY := d.seq.sub(p)
		stride := f.strides[p]
		kept, rows := keptRows*stride, (last-top)*4>>subY*stride
		from[p] = sized(from[p], rows+2*kept)
		copy(from[p][kept:][:rows], f.planes[p][top*4>>subY*stride:])
		if square > 0 {
			copy(from[p][:kept], d.squares[p][(square-1)*2*kept:])
		}
		if last < h.miRows {
			copy(from[p][kept+rows:], d.squares[p][square*2*kept+kept:][:kept])
		}
	}
	more := d.seq.depth - 8
	for r := top; r < last; r += 2 {
		upper, lower := d.grid[r*h.miCols:][:h.miCols], d.grid[(r+1)*h.miCols:][:h.miCols]
		for c := 0; c < h.miCols; c += 2 {
			index := index[c>>4]
			if index < 0 || upper[c].skip && upper[c+1].skip && lower[c].skip && lower[c+1].skip {
				continue
			}
			luma, chroma := h.cdefY[index], h.cdefUV[index]
			direction, variance := 0, 0
			if luma[0]|chroma[0] != 0 {
				direction, variance = d.direction(from[0][(keptRows+(r-top)*4)*f.strides[0]+c*4:])
			}
			edge := r == 0 || c == 0 || r+2 >= h.miRows || c+2 >= h.miCols || d.seq.depth > 10
			if first, second := luma[0]<<more, luma[1]<<more; first|second != 0 {
				way := direction
				if first == 0 {
					way = 0
				} else if variance == 0 {
					first = 0
				} else {
					first = (first*(4+min(bits.Len(uint(variance>>6)|1)-1, 12)) + 8) >> 4
				}
				d.dering(from, top, 0, r, c, first, second, way, h.cdefDamping+more, edge)
			}
			if d.seq.count == 1 || chroma == [2]int{} {
				continue
			}
			way := 0
			if chroma[0] != 0 {
				way = int(cdefUvDir[d.seq.subX][d.seq.subY][direction])
			}
			d.dering(from, top, 1, r, c, chroma[0]<<more, chroma[1]<<more, way, h.cdefDamping+more-1, edge)
			d.dering(from, top, 2, r, c, chroma[0]<<more, chroma[1]<<more, way, h.cdefDamping+more-1, edge)
		}
	}
}

// direction finds which way the lines of an 8x8 square run, and how clearly (7.15.2).
func (d *job) direction(from []uint16) (best, variance int) {
	var sums [8][15]int32
	stride := d.cur.strides[0]
	shift := uint(d.seq.depth-8) & 15
	for i := range 8 {
		row := from[i*stride:][:8]
		for j, v := range row {
			x := int32(v>>shift) - 128
			sums[0][i+j] += x
			sums[1][i+j/2] += x
			sums[2][i] += x
			sums[3][3+i-j/2] += x
			sums[4][7+i-j] += x
			sums[5][3-i/2+j] += x
			sums[6][j] += x
			sums[7][i/2+j] += x
		}
	}
	var cost [8]int32
	for i := range 8 {
		cost[2] += sums[2][i] * sums[2][i]
		cost[6] += sums[6][i] * sums[6][i]
	}
	cost[2] *= 105
	cost[6] *= 105
	weights := [8]int32{0, 840, 420, 280, 210, 168, 140, 120}
	for i := range 7 {
		w := weights[i+1]
		cost[0] += (sums[0][i]*sums[0][i] + sums[0][14-i]*sums[0][14-i]) * w
		cost[4] += (sums[4][i]*sums[4][i] + sums[4][14-i]*sums[4][14-i]) * w
	}
	cost[0] += sums[0][7] * sums[0][7] * 105
	cost[4] += sums[4][7] * sums[4][7] * 105
	for i := 1; i < 8; i += 2 {
		s := &sums[i]
		for j := range 5 {
			cost[i] += s[3+j] * s[3+j]
		}
		cost[i] *= 105
		for j := range 3 {
			cost[i] += (s[j]*s[j] + s[10-j]*s[10-j]) * weights[2*j+2]
		}
	}
	for i, v := range cost {
		if v > cost[best] {
			best = i
		}
	}
	return best, int(cost[best]-cost[(best+4)&7]) >> 10
}

// dering filters an 8x8 square of luma, or the chroma over it, along and across its lines.
func (d *job) dering(from *band, top, plane, r, c, first, second, way, damping int, edge bool) {
	subX, subY := d.seq.sub(plane)
	stride := d.cur.strides[plane]
	w, h := 8>>subX, 8>>subY
	at := (keptRows+(r-top)*4>>subY)*stride + c*4>>subX
	src, to := from[plane], d.cur.planes[plane][(r*4>>subY)*stride+c*4>>subX:]
	weights := &cdefPriTaps[first>>(d.seq.depth-8)&1]
	if edge {
		width, height := d.h.miCols*4>>subX, d.h.miRows*4>>subY
		x0, y0 := c*4>>subX, r*4>>subY
		for i := range h {
			for k := range w {
				v := int(src[at+i*stride+k])
				sum, most, least := 0, v, v
				tap := func(way, far, strength, weight int) {
					dy, dx := int(cdefDirections[way&7][far][0]), int(cdefDirections[way&7][far][1])
					for _, sign := range [2]int{-1, 1} {
						i, k := i+sign*dy, k+sign*dx
						if y0+i >= 0 && x0+k >= 0 && y0+i < height && x0+k < width {
							p := int(src[at+i*stride+k])
							sum += weight * constrain(p-v, strength, damping)
							most, least = max(most, p), min(least, p)
						}
					}
				}
				for far := range 2 {
					tap(way, far, first, int(weights[far]))
					tap(way-2, far, second, 2-far)
					tap(way+2, far, second, 2-far)
				}
				to[i*stride+k] = uint16(max(least, min(v+(8+sum-toInt(sum < 0))>>4, most)))
			}
		}
		return
	}
	table := d.curves.luma
	if plane > 0 {
		table = d.curves.chroma
	}
	offset := func(way, k int) int {
		o := &cdefDirections[way&7][k]
		return int(o[0])*stride + int(o[1])
	}
	along, right, left := [2]int{offset(way, 0), offset(way, 1)}, [2]int{offset(way+2, 0), offset(way+2, 1)}, [2]int{offset(way-2, 0), offset(way-2, 1)}
	var t taps
	for i := range h {
		row, x := to[i*stride:][:w], src[at:][:w]
		t.start(x)
		if first != 0 {
			t.pair(src, at, along, table[first], int32(weights[0]), int32(weights[1]))
		}
		if second != 0 {
			t.pair(src, at, right, table[second], 2, 1)
			t.pair(src, at, left, table[second], 2, 1)
		}
		for i := range row {
			i &= 7
			s := t.sums[i]
			row[i] = uint16(max(t.least[i], min(t.x[i]+(8+s+s>>31)>>4, t.most[i])))
		}
		at += stride
	}
}

// taps is what the neighbors of up to eight samples add up to.
type taps struct {
	w                    int
	x, sums, most, least [8]int32
}

func (t *taps) start(x []uint16) {
	t.w = len(x)
	for i, v := range x {
		t.x[i&7] = int32(v)
	}
	t.sums, t.most, t.least = [8]int32{}, t.x, t.x
}

// pair adds the neighbors at two distances, on both sides of each sample.
func (t *taps) pair(src []uint16, at int, off [2]int, curve *[2048]int8, near, far int32) {
	if t.w == 8 {
		a, b := (*[8]uint16)(src[at+off[0]:]), (*[8]uint16)(src[at-off[0]:])
		c, d := (*[8]uint16)(src[at+off[1]:]), (*[8]uint16)(src[at-off[1]:])
		for i := range 8 {
			v, pa, pb, pc, pd := t.x[i], int32(a[i]), int32(b[i]), int32(c[i]), int32(d[i])
			t.sums[i] += near*(int32(curve[(pa-v)&2047])+int32(curve[(pb-v)&2047])) +
				far*(int32(curve[(pc-v)&2047])+int32(curve[(pd-v)&2047]))
			t.most[i] = max(t.most[i], pa, pb, pc, pd)
			t.least[i] = min(t.least[i], pa, pb, pc, pd)
		}
		return
	}
	a, b := (*[4]uint16)(src[at+off[0]:]), (*[4]uint16)(src[at-off[0]:])
	c, d := (*[4]uint16)(src[at+off[1]:]), (*[4]uint16)(src[at-off[1]:])
	for i := range 4 {
		v, pa, pb, pc, pd := t.x[i], int32(a[i]), int32(b[i]), int32(c[i]), int32(d[i])
		t.sums[i] += near*(int32(curve[(pa-v)&2047])+int32(curve[(pb-v)&2047])) +
			far*(int32(curve[(pc-v)&2047])+int32(curve[(pd-v)&2047]))
		t.most[i] = max(t.most[i], pa, pb, pc, pd)
		t.least[i] = min(t.least[i], pa, pb, pc, pd)
	}
}

// upscale brings a row of a frame coded narrower than it is shown to its full width (7.16).
func (d *job) upscale(plane int, out, in []uint16) {
	h := d.h
	most := int32(1)<<d.seq.depth - 1
	subX, _ := d.seq.sub(plane)
	narrow, wide := (h.width+subX)>>subX, (h.upscaled+subX)>>subX
	step := (narrow<<14 + wide/2) / wide
	off := wide*step - narrow<<14
	start := ((-((wide-narrow)<<13)+wide/2)/wide + 128 - off/2) & (1<<14 - 1)
	last := h.miCols*4>>subX - 1
	in, out = in[:last+1], out[:wide]
	for x := range out {
		at := start + x*step - 1<<14
		taps := &upscaleFilter[at>>8&63]
		first := at>>14 - 3
		sum := int32(64)
		if first >= 0 && first+7 <= last {
			for k, v := range in[first:][:8] {
				sum += int32(taps[k]) * int32(v)
			}
		} else {
			for k, t := range taps {
				sum += int32(t) * int32(in[max(0, min(first+k, last))])
			}
		}
		out[x] = uint16(max(0, min(sum>>7, most)))
	}
}
