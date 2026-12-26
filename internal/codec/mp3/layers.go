package mp3

// MPEG audio's first two layers, which DVDs, broadcasts and camcorders use: each band's
// samples as plain numbers of as many bits as the frame gives it. After the public domain
// minimp3, as is the rest.

// allocation is how a run of bands codes its number of bits: where in kinds the codes begin,
// and their length.
type allocation struct{ from, bits, bands int }

var (
	allocationsI   = []allocation{{76, 4, 32}}
	allocationsLow = []allocation{{60, 4, 4}, {44, 3, 7}, {44, 2, 19}}
	allocationsII  = []allocation{{0, 4, 3}, {16, 4, 8}, {32, 3, 12}, {40, 2, 7}}
	allocationsFew = []allocation{{44, 4, 2}, {44, 3, 10}}
	// kinds are bits a sample, or 17 to 19 for three samples of 3, 5 or 9 steps in one number.
	kinds = [92]uint8{
		0, 17, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
		0, 17, 18, 3, 19, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 16,
		0, 17, 18, 3, 19, 4, 5, 16,
		0, 17, 18, 16,
		0, 17, 18, 19, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
		0, 17, 18, 3, 19, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14,
		0, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
	}
	// steps is how many a sample of each kind has.
	steps = [20]float32{0, 0, 3, 7, 15, 31, 63, 127, 255, 511, 1023, 2047, 4095, 8191, 16383, 32767, 65535, 3, 5, 9}
	// thirds are 2^(-n/3).
	thirds = [3]float32{1, 0.7937005, 0.62996052}
)

// early decodes a frame of layer I or II.
func (d *decoder) early(r *bitReader, h [4]byte, layer int) error {
	mode := h[3] >> 6
	stereo := 32 // Bands from here on share one sound between the channels.
	switch mode {
	case 3:
		stereo = 0
	case 1:
		stereo = int(h[3]>>4&3)*4 + 4
	}
	list, bands := allocationsI, 32
	switch {
	case layer == 1:
	case h[1]&8 == 0:
		list, bands = allocationsLow, 30
	default:
		list, bands = allocationsII, 27
		kbps := [16]int{192, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}[h[2]>>4]
		if mode != 3 {
			kbps /= 2
		}
		freq := h[2] >> 2 & 3
		if kbps < 56 {
			if list, bands = allocationsFew, 8; freq == 2 {
				bands = 12
			}
		} else if kbps >= 96 && freq != 1 {
			bands = 30
		}
	}
	stereo = min(stereo, bands)
	var kind [32][2]uint8
	band := 0
	for _, a := range list {
		for range a.bands {
			if band == bands {
				break
			}
			kind[band][0] = kinds[a.from+r.u(a.bits)]
			if kind[band][1] = kind[band][0]; band < stereo {
				kind[band][1] = kinds[a.from+r.u(a.bits)]
			}
			if mode == 3 {
				kind[band][1] = 0
			}
			band++
		}
	}
	// Which of the three parts of the frame get a scale of their own.
	var shares [32][2]int
	for b := range bands {
		for c, k := range kind[b] {
			if k != 0 && layer == 2 {
				shares[b][c] = r.u(2)
			} else {
				shares[b][c] = 2
			}
		}
	}
	var scales [32][2][3]float32
	for b := range bands {
		for c, k := range kind[b] {
			if k == 0 {
				continue
			}
			mask, last := 4+19>>shares[b][c]&3, float32(0)
			for part := range 3 {
				if mask>>(2-part)&1 != 0 {
					v := r.u(6)
					last = 2 * thirds[v%3] / float32(int(1)<<(v/3)) / (steps[k] * 32768)
				}
				scales[b][c][part] = last
			}
		}
	}
	at := 0
	for part := range 3 {
		if layer == 1 && part > 0 {
			break
		}
		clear(d.state[0].freq[:])
		clear(d.state[1].freq[:])
		size := 3
		if layer == 1 {
			size = 1
		}
		for from := 0; from < 12; from += size {
			for b := range bands {
				for c := range 2 {
					k := kind[b][c]
					if k == 0 || c == 1 && b >= stereo {
						continue
					}
					to := d.state[c].freq[b*18+from:][:size]
					if k < 17 {
						half := 1<<(k-1) - 1
						for i := range to {
							to[i] = float32(r.u(int(k)) - half)
						}
						continue
					}
					n := 2<<(k-17) + 1
					code := r.u(n + 2 - n>>3)
					for i := range to {
						to[i] = float32(code%n - n/2)
						code /= n
					}
				}
			}
		}
		if r.at > len(r.data)*8 {
			return errFrame
		}
		copy(d.state[1].freq[stereo*18:], d.state[0].freq[stereo*18:])
		for c := range d.channels {
			for b := range bands {
				for i := range 12 {
					d.state[c].freq[b*18+i] *= scales[b][c][part]
				}
			}
			d.state[c].synthesize(d.out[c][at:][:384])
		}
		at += 384
	}
	return nil
}
