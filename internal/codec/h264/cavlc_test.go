package h264

import "testing"

// Every code word must be found by its table, whatever bits follow it.
func TestCodeTables(t *testing.T) {
	ahead := func(bits string, rest uint32) uint32 {
		v := rest
		for i, b := range bits {
			v &^= 1 << (31 - i)
			if b == '1' {
				v |= 1 << (31 - i)
			}
		}
		return v
	}
	for _, rest := range []uint32{0, 0xffffffff, 0x55555555} {
		for i, codes := range tokenCodes {
			for _, c := range codes {
				v := ahead(c.bits, rest)
				zeros := 0
				for zeros < 15 && v>>(31-zeros)&1 == 0 {
					zeros++
				}
				if w := tokens[i][zeros*8+int(v<<(zeros+1)>>29)]; w.value != c.value || int(w.size) != len(c.bits) {
					t.Errorf("token table %d, %s: %v", i, c.bits, w)
				}
			}
		}
		for i, codes := range zerosCodes {
			for _, c := range codes {
				if w := zerosAhead[i][ahead(c.bits, rest)>>23]; w.value != c.value || int(w.size) != len(c.bits) {
					t.Errorf("zeros table %d, %s: %v", i, c.bits, w)
				}
			}
		}
	}
}
