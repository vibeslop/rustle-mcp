package av1

// Film grain (7.18.3). It is made of a small patch of noise, the same for all decoders.

const (
	patchWide, patchHigh = 82, 73
)

type noise struct {
	register    uint32
	patches     [3][patchHigh][patchWide]int32
	curves      [3][257]int32
	least, most int32
}

func (n *noise) random(bits int) int {
	r := n.register
	bit := (r ^ r>>1 ^ r>>3 ^ r>>12) & 1
	n.register = r>>1 | bit<<15
	return int(n.register>>(16-bits)) & (1<<bits - 1)
}

func round2(v int32, n int) int32 { return (v + 1<<n>>1) >> n }

func makeNoise(g *grain, l *layout) *noise {
	n := &noise{}
	center := int32(128) << (l.depth - 8)
	n.least, n.most = -center, center-1
	clamp := func(v int32) int32 { return max(n.least, min(v, n.most)) }
	for p := range l.count {
		w, h := patchWide, patchHigh
		seed := [3]uint32{0, 0xb524, 0x49d8}[p]
		if p > 0 {
			if l.subX == 1 {
				w = 44
			}
			if l.subY == 1 {
				h = 38
			}
		}
		patch := &n.patches[p]
		n.register = uint32(g.seed) ^ seed
		points := g.points[p]
		if p > 0 && g.fromLuma {
			points = g.points[0]
		}
		if len(points) > 0 || p > 0 && g.fromLuma {
			for y := range h {
				for x := range w {
					patch[y][x] = round2(int32(gaussianSequence[n.random(11)]), 12-l.depth+g.scaleShift)
				}
			}
		}
		for y := 3; y < h; y++ {
			for x := 3; x < w-3; x++ {
				sum, at := int32(0), 0
				for dy := -g.lag; dy <= 0; dy++ {
					for dx := -g.lag; dx <= g.lag; dx++ {
						if dy == 0 && dx == 0 {
							break
						}
						sum += patch[y+dy][x+dx] * int32(g.coefficients[p][at])
						at++
					}
				}
				if p > 0 && len(g.points[0]) > 0 {
					luma := int32(0)
					atX, atY := (x-3)<<l.subX+3, (y-3)<<l.subY+3
					for i := range l.subY + 1 {
						for j := range l.subX + 1 {
							luma += n.patches[0][atY+i][atX+j]
						}
					}
					sum += round2(luma, l.subX+l.subY) * int32(g.coefficients[p][at])
				}
				patch[y][x] = clamp(patch[y][x] + round2(sum, g.shift))
			}
		}
		if len(points) == 0 {
			continue
		}
		curve := &n.curves[p]
		for x := range points[0][0] {
			curve[x] = int32(points[0][1])
		}
		for i, to := range points[1:] {
			from := points[i]
			wide := to[0] - from[0]
			if wide <= 0 {
				continue
			}
			slope := (to[1] - from[1]) * ((65536 + wide>>1) / wide)
			for x := range wide {
				curve[from[0]+x] = int32(from[1] + (x*slope+32768)>>16)
			}
		}
		last := points[len(points)-1]
		for x := last[0]; x < len(curve); x++ {
			curve[x] = int32(last[1])
		}
	}
	return n
}

// strength is how much noise a sample of a value gets.
func (n *noise) strength(plane int, v int32, more uint) int32 {
	x := v >> (more & 15)
	from := n.curves[plane][x&255]
	if more == 0 {
		return from
	}
	return from + round2((n.curves[plane][x&255+1]-from)*(v-x<<(more&15)), int(more))
}

// stripe lays out patches side by side for some rows of a stripe of 32 luma rows. The random
// numbers, and so the places in the patch, depend on the stripe alone.
func (n *noise) stripe(to []int32, g *grain, number, plane, from, rows, w, subX, subY int) {
	register := uint32(g.seed) ^ uint32((number*37+178)&255)<<8 ^ uint32((number*173+105)&255)
	own := noise{register: register}
	patch := &n.patches[plane]
	for x := 0; x < w<<subX; x += 32 {
		random := own.random(8)
		offsetX, offsetY := random>>4, random&15
		atX, atY := 9+offsetX*2, 9+offsetY*2
		if subX == 1 {
			atX = 6 + offsetX
		}
		if subY == 1 {
			atY = 6 + offsetY
		}
		start := x >> subX
		for i := range rows {
			line, in := to[i*w:][:w], patch[atY+from+i][atX:]
			for j := range min(34>>subX, w-start) {
				v := in[j]
				if g.overlap && x > 0 {
					old := line[start+j]
					switch {
					case subX == 1 && j == 0:
						v = max(n.least, min(round2(old*23+v*22, 5), n.most))
					case subX == 0 && j == 0:
						v = max(n.least, min(round2(old*27+v*17, 5), n.most))
					case subX == 0 && j == 1:
						v = max(n.least, min(round2(old*17+v*27, 5), n.most))
					}
				}
				line[start+j] = v
			}
		}
	}
}

// roughen makes a copy of a frame with its grain.
func (f *frame) roughen(to *raster) {
	g := &f.grain
	width, height := f.upscaled, f.height
	n := makeNoise(g, &f.layout)
	more := f.depth - 8
	least, mostLuma, mostChroma := int32(0), int32(256)<<more-1, int32(256)<<more-1
	top := mostLuma
	if g.restrictedRange {
		least, mostLuma, mostChroma = 16<<more, 235<<more, 240<<more
		if f.seq.matrix == 0 {
			mostChroma = mostLuma
		}
	}
	spread((height+31)>>5, func(number int) {
		buffer := make([]int32, (34+2)*width)
		for p := range f.planes {
			if p >= f.layout.count {
				break
			}
			subX, subY := f.sub(p)
			w, h := (width+subX)>>subX, (height+subY)>>subY
			stride := f.strides[p]
			from, rows := number*32>>subY, 32>>subY
			rows = min(rows, h-from)
			in, out := f.planes[p], to.planes[p]
			if len(g.points[p]) == 0 && !(p > 0 && g.fromLuma) {
				copy(out[from*stride:][:rows*stride], in[from*stride:])
				continue
			}
			own, before := buffer[:rows*w], buffer[rows*w:]
			n.stripe(own, g, number, p, 0, rows, w, subX, subY)
			if g.overlap && number > 0 {
				shared := min(2>>subY, rows)
				n.stripe(before, g, number-1, p, 32>>subY, shared, w, subX, subY)
				for i := range shared {
					a, b := int32(23), int32(22)
					if subY == 0 {
						if a, b = 27, 17; i == 1 {
							a, b = 17, 27
						}
					}
					for x := range w {
						own[i*w+x] = max(n.least, min(round2(before[i*w+x]*a+own[i*w+x]*b, 5), n.most))
					}
				}
			}
			for y := range rows {
				source, row, grains := in[(from+y)*stride:][:w], out[(from+y)*stride:][:w], own[y*w:][:w]
				if p == 0 {
					for x, v := range source {
						row[x] = uint16(max(least, min(int32(v)+round2(n.strength(0, int32(v), uint(more))*grains[x], g.scaling), mostLuma)))
					}
					continue
				}
				luma := f.planes[0][((from+y)<<subY)*f.strides[0]:][:width]
				for x, v := range source {
					level := int32(luma[x<<subX])
					if subX == 1 {
						level = (level + int32(luma[min(x<<1+1, width-1)]) + 1) >> 1
					}
					if !g.fromLuma {
						mixed := level*int32(g.lumaMult[p]) + int32(v)*int32(g.mult[p])
						level = max(0, min(mixed>>6+int32(g.offset[p])<<more, top))
					}
					row[x] = uint16(max(least, min(int32(v)+round2(n.strength(p, level, uint(more))*grains[x], g.scaling), mostChroma)))
				}
			}
		}
	})
}

// sub is how much coarser a plane is than luma.
func (l *layout) sub(plane int) (x, y int) {
	if plane == 0 {
		return 0, 0
	}
	return l.subX, l.subY
}
