package vp8

import (
	"fmt"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// usual are the probabilities a keyframe starts from.
var usual = chances{
	tokens: usualTokens,
	motion: [2][19]uint8{
		{162, 128, 225, 146, 172, 147, 214, 39, 156, 128, 129, 132, 75, 145, 178, 206, 239, 254, 254},
		{164, 128, 204, 170, 119, 235, 140, 230, 228, 128, 130, 130, 74, 148, 180, 203, 236, 254, 254},
	},
	luma: [4]uint8{112, 86, 140, 37}, chroma: [3]uint8{162, 101, 204},
}

var motionChanges = [2][19]uint8{
	{237, 246, 253, 253, 254, 254, 254, 254, 254, 254, 254, 254, 254, 254, 250, 250, 252, 254, 254},
	{231, 243, 245, 253, 254, 254, 254, 254, 254, 254, 254, 254, 254, 254, 251, 251, 254, 254, 254},
}

// signed reads a number of n bits and then its sign.
func signed(b *bitstream.Boolean, n int) int {
	v := b.Bits(n)
	if b.Read(128) != 0 {
		return -v
	}
	return v
}

// perhaps reads a signed number that may be left out.
func perhaps(b *bitstream.Boolean, n int) int {
	if b.Read(128) == 0 {
		return 0
	}
	return signed(b, n)
}

// start reads the header, and returns what follows its part of the frame.
func (d *decoder) start(data []byte) ([]byte, error) {
	if len(data) < 3 {
		return nil, damaged("a frame of 2 bytes")
	}
	tag := int(data[0]) | int(data[1])<<8 | int(data[2])<<16
	data = data[3:]
	d.key, d.version, d.show = tag&1 == 0, tag>>1&7, tag>>4&1 != 0
	size := tag >> 5
	if d.key {
		if len(data) < 7 || data[0] != 0x9d || data[1] != 1 || data[2] != 0x2a {
			return nil, damaged("start of a keyframe")
		}
		// The top two bits of each ask for the picture to be stretched, which players don't.
		w, h := (int(data[3])|int(data[4])<<8)&0x3fff, (int(data[5])|int(data[6])<<8)&0x3fff
		data = data[7:]
		if w == 0 || h == 0 {
			return nil, damaged("size")
		}
		if w*h > 8192*4352 {
			return nil, fmt.Errorf("vp8: %dx%d: %w", w, h, codec.ErrUnsupported)
		}
		d.resize(w, h)
	} else if d.refs[last] == nil || d.refs[golden] == nil || d.refs[altered] == nil {
		return nil, damaged("no keyframe yet")
	}
	if size == 0 || size > len(data) {
		return nil, damaged("size of the first part")
	}
	b := &d.modes
	b.Start(data[:size])
	yes := func() bool { return b.Read(128) != 0 }
	if d.key {
		b.Bits(2) // the color space, of which there is one, and whether sums stay within 8 bits
		d.chances, d.flipped = usual, [4]bool{}
		d.absolute, d.segmentIndex, d.segmentLevel = false, [4]int{}, [4]int{}
		d.refAdjust, d.modeAdjust = [4]int{}, [4]int{}
	}
	d.updateMap = false
	if d.segmented = yes(); d.segmented {
		d.updateMap = yes()
		if yes() {
			d.absolute = yes()
			for i := range d.segmentIndex {
				d.segmentIndex[i] = perhaps(b, 7)
			}
			for i := range d.segmentLevel {
				d.segmentLevel[i] = perhaps(b, 6)
			}
		}
		if d.updateMap {
			for i := range d.mapChances {
				d.mapChances[i] = 255
				if yes() {
					d.mapChances[i] = uint8(b.Bits(8))
				}
			}
		}
	}
	d.simple, d.level, d.sharp = yes(), b.Bits(6), b.Bits(3)
	if d.adjusted = yes(); d.adjusted && yes() {
		for _, list := range [2]*[4]int{&d.refAdjust, &d.modeAdjust} {
			for i := range list {
				if yes() {
					list[i] = signed(b, 6)
				}
			}
		}
	}
	d.partitions = 1 << b.Bits(2)
	d.index = b.Bits(7)
	for i := range d.deltas {
		d.deltas[i] = perhaps(b, 4)
	}
	d.refresh, d.copied = [4]bool{false, true, true, true}, [4]int{}
	if !d.key {
		d.refresh[golden], d.refresh[altered] = yes(), yes()
		for to := golden; to <= altered; to++ {
			if !d.refresh[to] {
				d.copied[to] = b.Bits(2)
			}
		}
		d.flipped[golden], d.flipped[altered] = yes(), yes()
	}
	keep := yes()
	if !d.key {
		d.refresh[last] = yes()
	}
	if d.restore = !keep; d.restore {
		d.saved = d.chances
	}
	for i := range d.chances.tokens {
		for j := range d.chances.tokens[i] {
			for k := range d.chances.tokens[i][j] {
				for l, p := range tokenChanges[i][j][k] {
					if b.Read(p) != 0 {
						d.chances.tokens[i][j][k][l] = uint8(b.Bits(8))
					}
				}
			}
		}
	}
	if d.skips = yes(); d.skips {
		d.skip = uint8(b.Bits(8))
	}
	if d.key {
		return data[size:], nil
	}
	d.moving, d.older, d.altered = uint8(b.Bits(8)), uint8(b.Bits(8)), uint8(b.Bits(8))
	if yes() {
		for i := range d.luma {
			d.luma[i] = uint8(b.Bits(8))
		}
	}
	if yes() {
		for i := range d.chroma {
			d.chroma[i] = uint8(b.Bits(8))
		}
	}
	for i := range d.motion {
		for j, p := range motionChanges[i] {
			if b.Read(p) != 0 {
				d.motion[i][j] = uint8(max(b.Bits(7)<<1, 1))
			}
		}
	}
	return data[size:], nil
}

// resize makes room for frames of another size.
func (d *decoder) resize(w, h int) {
	across, down := (w+15)/16, (h+15)/16
	d.width, d.height = w, h
	if across != d.across || down != d.down {
		d.Flush() // frames of another size are no use
		d.across, d.down, d.stride = across, down, across+1
		d.blocks = make([]macroblock, d.stride*(down+1))
		d.aboveParts, d.aboveAny = make([]uint8, 4*across), make([][9]uint8, across)
	}
}

// split finds the partitions the coefficients are in, for every so many rows.
func (d *decoder) split(data []byte) error {
	sizes := data
	if len(data) < 3*(d.partitions-1) {
		return damaged("sizes of partitions")
	}
	data = data[3*(d.partitions-1):]
	for i := range d.partitions {
		size := len(data)
		if i < d.partitions-1 {
			// One that is cut short still has its beginning.
			size = min(int(sizes[3*i])|int(sizes[3*i+1])<<8|int(sizes[3*i+2])<<16, size)
		}
		d.tokens[i].Start(data[:size])
		data = data[size:]
	}
	return nil
}
