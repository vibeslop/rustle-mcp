package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// arithmetic reads a slice coded with CABAC.
type arithmetic struct{ bitstream.Arithmetic }

// The contexts of a block's coefficients, by its kind: luma DC, AC and 4x4, chroma DC and
// AC, luma 8x8, chroma DC of 4:2:2.
var (
	codedAt = [7]int{85, 89, 93, 97, 101, 460, 97}
	// The second rows are for field macroblocks.
	sigAt   = [2][7]int{{105, 120, 134, 149, 152, 402, 149}, {277, 292, 306, 321, 324, 436, 321}}
	lastAt  = [2][7]int{{166, 181, 195, 210, 213, 417, 210}, {338, 353, 367, 382, 385, 451, 382}}
	levelAt = [7]int{227, 237, 247, 257, 266, 426, 257}
)

const (
	ofField = 8
	ofPlane = 16
	// contextsOfPlane is how far the contexts of a chroma plane of 4:4:4 are from luma's.
	contextsOfPlane = 512
)

const (
	lumaDC = iota
	lumaAC
	luma4
	chromaDC
	chromaAC
	luma8
	chromaTall // chroma DC of 4:2:2
)

// readMap reads a block that has coefficients: count positions of them, put at to[scan[i]]
// after multiplying by by[i] (nil: as they are). It returns how many there are.
//
// kind is a block of field macroblocks if ofField is added to it, and one of the chroma planes
// of 4:4:4 if ofPlane is, once or twice.
func readMap[C int16 | int32](a *arithmetic, to []C, kind, count int, scan []uint8, by []int32) int {
	var places [64]uint8
	n := 0
	plane := kind / ofPlane * contextsOfPlane
	fields := kind / ofField % 2
	kind %= ofField
	sig, last := sigAt[fields][kind]+plane, lastAt[fields][kind]+plane
	i := 0
	if kind == luma8 {
		for ; i < 63; i++ {
			if a.Bin(sig+int(sigEight[fields][i])) != 0 {
				places[n] = uint8(i)
				n++
				if a.Bin(last+int(lastEight[i])) != 0 {
					break
				}
			}
		}
	} else if kind == chromaTall {
		for ; i < count-1; i++ {
			if a.Bin(sig+min(i>>1, 2)) != 0 {
				places[n] = uint8(i)
				n++
				if a.Bin(last+min(i>>1, 2)) != 0 {
					break
				}
			}
		}
	} else {
		for ; i < count-1; i++ {
			if a.Bin(sig+i) != 0 {
				places[n] = uint8(i)
				n++
				if a.Bin(last+i) != 0 {
					break
				}
			}
		}
	}
	if i == count-1 {
		places[n&63] = uint8(i)
		n++
	}
	base, most := levelAt[kind]+plane, 4
	if kind == chromaDC || kind == chromaTall {
		most = 3
	}
	ones, more := 1, 0
	for k := n - 1; k >= 0; k-- {
		place := places[k&63]
		level := int32(1)
		first := ones
		if more > 0 {
			first = 0
		}
		if a.Bin(base+first) == 0 {
			ones = min(ones+1, 4)
		} else {
			context := base + 5 + min(more, most)
			level = 2
			for level < 15 && a.Bin(context) != 0 {
				level++
			}
			if level == 15 {
				k := 0
				for ; k < 24 && a.Bypass() != 0; k++ { // more than 15 for deep samples
					level += 1 << k
				}
				for k--; k >= 0; k-- {
					level += int32(a.Bypass()) << k
				}
			}
			more++
		}
		if a.Bypass() != 0 {
			level = -level
		}
		if by != nil {
			level = (level*by[place&63] + 32) >> 6
		}
		to[scan[place&63]&63] = C(level)
	}
	return n
}
