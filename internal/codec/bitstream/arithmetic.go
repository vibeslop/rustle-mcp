package bitstream

import (
	"encoding/binary"
	"math/bits"
)

// Arithmetic is the CABAC decoding engine (9.3): binary symbols whose odds each context
// learns as it goes.
type Arithmetic struct {
	data []byte
	at   int
	span uint32 // codIRange, 9 bits
	// value is codIOffset followed by `spare` bits read ahead.
	value uint64
	spare int
	// States are the contexts: the probability's index twice, plus the likelier symbol.
	States [2048]uint8
}

// next is the state after the likelier symbol (0) and after the other (1).
var nextState = func() (next [2][128]uint8) {
	for s := range 64 {
		for mps := range 2 {
			next[0][s*2+mps] = uint8(min(s+1, max(s, 62))*2 + mps)
			after := int(afterLPS[s])
			if s == 0 {
				next[1][mps] = uint8(after*2 + 1 - mps)
			} else {
				next[1][s*2+mps] = uint8(after*2 + mps)
			}
		}
	}
	return next
}()

// Learn sets each context from its two numbers and the slice's QP: a slope in sixteenths and
// an offset (9.3.1).
func (a *Arithmetic) Learn(contexts [][2]int8, qp int) {
	for i, c := range contexts {
		s := min(max(int(c[0])*qp>>4+int(c[1]), 1), 126)
		if s < 64 {
			a.States[i] = uint8((63 - s) * 2)
		} else {
			a.States[i] = uint8((s-64)*2 + 1)
		}
	}
}

// Restart begins reading at byte `at`, keeping the contexts.
func (a *Arithmetic) Restart(data []byte, at int) {
	a.data, a.at, a.span, a.value, a.spare = data, at, 510, 0, -9
	a.fill()
}

// fill reads ahead. Past the end come zeros; Over tells.
func (a *Arithmetic) fill() {
	if a.at+4 <= len(a.data) {
		a.value = a.value<<32 | uint64(binary.BigEndian.Uint32(a.data[a.at:]))
	} else {
		var v uint64
		for k := range 4 {
			v <<= 8
			if a.at+k < len(a.data) {
				v |= uint64(a.data[a.at+k])
			}
		}
		a.value = a.value<<32 | v
	}
	a.at += 4
	a.spare += 32
}

// Over is whether more has been read than there is.
func (a *Arithmetic) Over() bool { return a.at-(a.spare>>3) > len(a.data)+2 }

func (a *Arithmetic) Bin(context int) uint32 {
	state := &a.States[context&2047]
	s := *state & 127
	low := uint32(lpsRange[s>>1][a.span>>6&3])
	span := a.span - low
	bound := uint64(span) << a.spare
	if a.value < bound {
		*state = nextState[0][s]
		shift := int(span>>8) ^ 1
		a.span = span << shift
		a.spare -= shift
		if a.spare < 0 {
			a.fill()
		}
		return uint32(s & 1)
	}
	a.value -= bound
	*state = nextState[1][s]
	shift := bits.LeadingZeros32(low) - 23
	a.span = low << shift
	a.spare -= shift
	if a.spare < 0 {
		a.fill()
	}
	return uint32(s&1) ^ 1
}

// Bypass is a symbol with even odds.
func (a *Arithmetic) Bypass() uint32 {
	a.spare--
	if a.spare < 0 {
		a.fill()
	}
	bound := uint64(a.span) << a.spare
	if a.value < bound {
		return 0
	}
	a.value -= bound
	return 1
}

// Bits is n symbols with even odds, at most 32.
func (a *Arithmetic) Bits(n int) uint32 {
	v := uint32(0)
	for range n {
		v = v<<1 | a.Bypass()
	}
	return v
}

// End is whether the slice, or the run of coded samples before raw ones, ends here.
func (a *Arithmetic) End() bool {
	a.span -= 2
	bound := uint64(a.span) << a.spare
	if a.value >= bound {
		return true
	}
	if a.span < 256 {
		a.span <<= 1
		a.spare--
		if a.spare < 0 {
			a.fill()
		}
	}
	return false
}

// Raw is the byte raw samples start at after End. The encoder ends with the last bit the
// engine has read, and fills up to a whole byte.
func (a *Arithmetic) Raw() int { return a.at - a.spare>>3 }

// Data is what is being read.
func (a *Arithmetic) Data() []byte { return a.data }

// lpsRange is table 9-44.
var lpsRange = [64][4]uint8{
	{128, 176, 208, 240}, {128, 167, 197, 227}, {128, 158, 187, 216}, {123, 150, 178, 205}, {116, 142, 169, 195}, {111, 135, 160, 185}, {105, 128, 152, 175}, {100, 122, 144, 166},
	{95, 116, 137, 158}, {90, 110, 130, 150}, {85, 104, 123, 142}, {81, 99, 117, 135}, {77, 94, 111, 128}, {73, 89, 105, 122}, {69, 85, 100, 116}, {66, 80, 95, 110},
	{62, 76, 90, 104}, {59, 72, 86, 99}, {56, 69, 81, 94}, {53, 65, 77, 89}, {51, 62, 73, 85}, {48, 59, 69, 80}, {46, 56, 66, 76}, {43, 53, 63, 72},
	{41, 50, 59, 69}, {39, 48, 56, 65}, {37, 45, 54, 62}, {35, 43, 51, 59}, {33, 41, 48, 56}, {32, 39, 46, 53}, {30, 37, 43, 50}, {29, 35, 41, 48},
	{27, 33, 39, 45}, {26, 31, 37, 43}, {24, 30, 35, 41}, {23, 28, 33, 39}, {22, 27, 32, 37}, {21, 26, 30, 35}, {20, 24, 29, 33}, {19, 23, 27, 31},
	{18, 22, 26, 30}, {17, 21, 25, 28}, {16, 20, 23, 27}, {15, 19, 22, 25}, {14, 18, 21, 24}, {14, 17, 20, 23}, {13, 16, 19, 22}, {12, 15, 18, 21},
	{12, 14, 17, 20}, {11, 14, 16, 19}, {11, 13, 15, 18}, {10, 12, 15, 17}, {10, 12, 14, 16}, {9, 11, 13, 15}, {9, 11, 12, 14}, {8, 10, 12, 14},
	{8, 9, 11, 13}, {7, 9, 11, 12}, {7, 9, 10, 12}, {7, 8, 10, 11}, {6, 8, 9, 11}, {6, 7, 9, 10}, {6, 7, 8, 9}, {2, 2, 2, 2},
}

// afterLPS is the state that follows a less probable symbol (table 9-45).
var afterLPS = [64]uint8{0, 0, 1, 2, 2, 4, 4, 5, 6, 7, 8, 9, 9, 11, 11, 12, 13, 13, 15, 15, 16, 16, 18, 18, 19, 19, 21, 21, 22, 22, 23, 24, 24, 25, 26, 26, 27, 27, 28, 29, 29, 30, 30, 30, 31, 32, 32, 33, 33, 33, 34, 34, 35, 35, 35, 36, 36, 36, 37, 37, 37, 38, 38, 63}
