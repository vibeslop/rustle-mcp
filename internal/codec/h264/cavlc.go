package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

import "math/bits"

// word is what the bits ahead start with: a value and how many bits it took, 0 for no code.
type word struct{ value, size uint8 }

// Code words of tokens have at most three bits after their first 1, so that the zeros ahead
// of it and those three bits find them.
var tokens = func() (t [5][16 * 8]word) {
	for i, codes := range tokenCodes {
		for _, c := range codes {
			zeros := 0
			for c.bits[zeros:] != "" && c.bits[zeros] == '0' {
				zeros++
			}
			rest := ""
			if zeros < len(c.bits) {
				rest = c.bits[zeros+1:]
			} else {
				zeros-- // all zeros: chroma DC's last, found below
			}
			fill(t[i][zeros*8:zeros*8+8], rest, word{c.value, uint8(len(c.bits))})
		}
	}
	// 000 0000 is a code of chroma DC, whatever follows.
	for _, c := range tokenCodes[3] {
		if c.bits == "0000000" {
			for i := 7 * 8; i < len(t[3]); i++ {
				t[3][i] = word{c.value, 7}
			}
			fill(t[3][6*8:7*8], "1", word{})
			for _, d := range tokenCodes[3] {
				if len(d.bits) >= 7 && d.bits[:7] == "0000001" {
					fill(t[3][6*8:7*8], d.bits[7:], word{d.value, uint8(len(d.bits))})
				}
			}
		}
	}
	return t
}()

// fill puts w at every index that begins with the given bits; len(to) is a power of two.
func fill(to []word, bitString string, w word) {
	at, size := 0, len(to)
	for _, b := range bitString {
		size /= 2
		if b == '1' {
			at += size
		}
	}
	for i := at; i < at+size; i++ {
		to[i] = w
	}
}

func spread(codes []code, to []word) { // to is indexed by the next bits
	for _, c := range codes {
		fill(to, c.bits, word{c.value, uint8(len(c.bits))})
	}
}

var zerosAhead = func() (t [15][512]word) {
	for i, codes := range zerosCodes {
		spread(codes, t[i][:])
	}
	return t
}()

var zerosAheadDC = func() (t [3][8]word) {
	for i, codes := range zerosCodesDC {
		spread(codes, t[i][:])
	}
	return t
}()

var zerosAheadTall = func() (t [7][32]word) {
	for i, codes := range zerosCodesTall {
		spread(codes, t[i][:])
	}
	return t
}()

var runs = func() (t [6][8]word) {
	for i, codes := range runCodes[:6] {
		spread(codes, t[i][:])
	}
	return t
}()

// reader reads headers, and slices coded with CAVLC.
type reader struct{ bitstream.Reader }

func newReader(data []byte) *reader { return &reader{bitstream.Reader{Data: data}} }

// readRuns reads a block with CAVLC (9.2) as readMap does with CABAC. near is how many
// coefficients the neighbouring blocks have on average. It returns -1 for a damaged block.
func readRuns[C int16 | int32](r *reader, to []C, kind, near, count int, scan []uint8, by []int32) int {
	ahead := r.Peek()
	var total, ones int
	dc := kind == chromaDC || kind == chromaTall
	if !dc && near >= 8 {
		v := int(ahead >> 26)
		r.At += 6
		if v == 3 {
			return 0
		}
		total, ones = v>>2+1, v&3
	} else {
		table := 3
		if kind == chromaTall {
			table = 4
		}
		if !dc {
			table = int([8]uint8{0, 0, 1, 1, 2, 2, 2, 2}[near&7])
		}
		zeros := bits.LeadingZeros32(ahead)
		if zeros > 15 {
			if table < 3 {
				return -1
			}
			zeros = 15 // seven zeros are a code, whatever follows
		}
		w := tokens[table][zeros*8+int(ahead<<(zeros+1)>>29)]
		if w.size == 0 {
			return -1
		}
		r.At += int(w.size)
		total, ones = int(w.value>>2), int(w.value&3)
	}
	if total == 0 {
		return 0
	}
	if total > count || ones > total {
		return -1
	}
	var levels [16]int32
	for i := range ones {
		levels[i] = 1 - 2*int32(r.U(1))
	}
	suffix := 0
	if total > 10 && ones < 3 {
		suffix = 1
	}
	for i := ones; i < total; i++ {
		prefix := bits.LeadingZeros32(r.Peek())
		if prefix > 25 {
			return -1
		}
		r.At += prefix + 1
		size := suffix
		if prefix == 14 && suffix == 0 {
			size = 4
		} else if prefix >= 15 {
			size = prefix - 3
		}
		v := int32(min(15, prefix))<<suffix + int32(r.U(size))
		if prefix >= 15 && suffix == 0 {
			v += 15
		}
		if prefix >= 16 {
			v += 1<<(prefix-3) - 4096
		}
		if i == ones && ones < 3 {
			v += 2
		}
		if v&1 == 0 {
			levels[i] = (v + 2) >> 1
		} else {
			levels[i] = (-v - 1) >> 1
		}
		if suffix == 0 {
			suffix = 1
		}
		if size := max(levels[i], -levels[i]); size > 3<<(suffix-1) && suffix < 6 {
			suffix++
		}
	}
	left := 0
	if total < count {
		var w word
		if kind == chromaTall {
			w = zerosAheadTall[total-1][r.Peek()>>27]
		} else if kind == chromaDC {
			w = zerosAheadDC[total-1][r.Peek()>>29]
		} else {
			w = zerosAhead[total-1][r.Peek()>>23]
		}
		if w.size == 0 {
			return -1
		}
		r.At += int(w.size)
		left = int(w.value)
	}
	place := left + total - 1
	if place >= count {
		return -1
	}
	for i := range total {
		level := levels[i]
		if by != nil {
			level = (level*by[place] + 32) >> 6
		}
		to[scan[place]&63] = C(level)
		if i == total-1 {
			break
		}
		run := 0
		if left > 0 {
			ahead := r.Peek()
			if left > 6 {
				if run = 7 - int(ahead>>29); run == 7 {
					run = bits.LeadingZeros32(ahead) + 4
					r.At += run - 3
				} else {
					r.At += 3
				}
			} else {
				w := runs[left-1][ahead>>29]
				run = int(w.value)
				r.At += int(w.size)
			}
			if left -= run; left < 0 {
				return -1
			}
		}
		place -= run + 1
	}
	return total
}
