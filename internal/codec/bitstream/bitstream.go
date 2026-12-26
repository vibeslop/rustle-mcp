// Package bitstream reads what H.264 and HEVC streams are made of: NAL units, the bits in
// them, and the arithmetic code of their slices.
package bitstream

import "math/bits"

// Reader reads a NAL unit's bits. Past the end it reads zeros and remembers that it did,
// so that parsing needs one check at the end and not one at every field.
type Reader struct {
	Data []byte
	At   int // in bits
}

// Unescape drops the bytes that keep start codes from appearing inside a NAL unit.
func Unescape(to, nal []byte) []byte {
	to = to[:0]
	zeros := 0
	for _, b := range nal {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		to = append(to, b)
	}
	return to
}

// Peek is the next 32 bits.
func (r *Reader) Peek() uint32 {
	i := r.At >> 3
	var v uint64
	if i+8 <= len(r.Data) {
		d := r.Data[i : i+8 : i+8]
		v = uint64(d[0])<<56 | uint64(d[1])<<48 | uint64(d[2])<<40 | uint64(d[3])<<32 | uint64(d[4])<<24
	} else {
		for k := range 5 {
			v <<= 8
			if i+k < len(r.Data) {
				v |= uint64(r.Data[i+k])
			}
		}
		v <<= 24
	}
	return uint32(v << (r.At & 7) >> 32)
}

// U reads n bits, at most 32.
func (r *Reader) U(n int) uint32 {
	if n == 0 {
		return 0
	}
	v := r.Peek() >> (32 - n)
	r.At += n
	return v
}

func (r *Reader) Flag() bool { return r.U(1) != 0 }

// UE reads an unsigned Exp-Golomb number (9.1).
func (r *Reader) UE() uint32 {
	zeros := bits.LeadingZeros32(r.Peek())
	if zeros >= 32 {
		r.At = len(r.Data)*8 + 1
		return 0
	}
	r.At += zeros
	return r.U(zeros+1) - 1
}

func (r *Reader) SE() int32 {
	v := r.UE()
	if v&1 != 0 {
		return int32(v>>1) + 1
	}
	return -int32(v >> 1)
}

func (r *Reader) Over() bool { return r.At > len(r.Data)*8 }

// More is whether anything but the trailing bits is left (more_rbsp_data).
func (r *Reader) More() bool {
	last := len(r.Data) - 1
	for last >= 0 && r.Data[last] == 0 {
		last--
	}
	if last < 0 {
		return false
	}
	return r.At < last*8+7-bits.TrailingZeros8(r.Data[last])
}

// Each calls fn for every NAL unit of a sample.
func Each(sample []byte, lengths int, fn func(nal []byte)) {
	if lengths > 0 && !(len(sample) > 4 && lengths == 4 && sample[0] == 0 && sample[1] == 0 && sample[2] == 0 && sample[3] == 1) {
		for len(sample) >= lengths {
			size := 0
			for _, b := range sample[:lengths] {
				size = size<<8 | int(b)
			}
			sample = sample[lengths:]
			if size < 0 || size > len(sample) {
				size = len(sample)
			}
			if size > 0 {
				fn(sample[:size])
			}
			sample = sample[size:]
		}
		return
	}
	start := -1
	for i := 0; i+2 < len(sample); i++ {
		if sample[i+2] > 1 {
			i += 2
			continue
		}
		if sample[i] == 0 && sample[i+1] == 0 && sample[i+2] == 1 {
			if start >= 0 {
				if end := trimmed(sample, start, i); end > start {
					fn(sample[start:end])
				}
			}
			start = i + 3
			i += 2
		}
	}
	if start >= 0 {
		if end := trimmed(sample, start, len(sample)); end > start {
			fn(sample[start:end])
		}
	}
}

func trimmed(b []byte, start, end int) int {
	for end > start && b[end-1] == 0 {
		end--
	}
	return end
}
