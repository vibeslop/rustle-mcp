package container

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

// Sun's AU and Apple's Core Audio Format.

func openAU(ctx context.Context, f *File, head []byte) (bool, error) {
	if string(head[:4]) != ".snd" {
		return false, nil
	}
	var d [24]byte
	if n, err := f.reader.ReadAt(ctx, d[:], 0); n < len(d) {
		return false, err
	}
	u := func(i int) int64 { return int64(binary.BigEndian.Uint32(d[i:])) }
	t := &Track{Kind: Audio, Codec: "pcm", Rate: int(u(16)), Channels: int(u(20))}
	switch u(12) {
	case 1:
		t.PCM = PCM{Bits: 8, Law: 'u'}
	case 27:
		t.PCM = PCM{Bits: 8, Law: 'a'}
	case 2, 3, 4, 5:
		t.PCM = PCM{Bits: 8 * int(u(12)-1), Big: true}
	case 6, 7:
		t.PCM = PCM{Bits: 32 * int(u(12)-5), Big: true, Float: true}
	default:
		return false, fmt.Errorf("%w: an AU file of kind %d", ErrUnknown, u(12))
	}
	from, to := u(4), f.reader.Size()
	if n := u(8); n != 0xffffffff && from+n < to {
		to = from + n
	}
	return f.steady(t, from, to)
}

// steady is a file of PCM in bytes [from, to).
func (f *File) steady(t *Track, from, to int64) (bool, error) {
	align := int64(t.Channels * t.PCM.Bits / 8)
	if t.Rate <= 0 || align <= 0 || t.Channels > 64 || from >= to {
		return false, fmt.Errorf("%w: a sound file without sound", ErrDamaged)
	}
	t.pieces(from, to-(to-from)%align, float64(align)*float64(t.Rate), align)
	f.sound(t)
	return true, nil
}

func openCAF(ctx context.Context, f *File, head []byte) (bool, error) {
	if string(head[:4]) != "caff" {
		return false, nil
	}
	b := &buffered{ctx: ctx, r: f.reader, ahead: 4096}
	size := f.reader.Size()
	t := &Track{Kind: Audio}
	var from, to int64
	var table []byte
	perPacket, each := 0, 0 // samples and bytes, 0 when they vary
	for at := int64(8); at+12 <= size; {
		h := b.view(at, 12)
		if len(h) < 12 {
			break
		}
		kind, length := string(h[:4]), int64(binary.BigEndian.Uint64(h[4:]))
		at += 12
		if length < 0 || length > size-at { // Only the sound may leave its length out.
			length = size - at
		}
		switch kind {
		case "desc":
			d := b.view(at, 32)
			if len(d) < 32 {
				return false, ErrDamaged
			}
			u := func(i int) int { return int(binary.BigEndian.Uint32(d[i:])) }
			t.Rate = int(math.Float64frombits(binary.BigEndian.Uint64(d)))
			flags := u(12)
			each, perPacket, t.Channels = u(16), u(20), u(24)
			switch format := string(d[8:12]); format {
			case "lpcm":
				t.Codec, t.PCM = "pcm", PCM{Bits: u(28), Float: flags&1 != 0, Big: flags&2 == 0}
				if t.Channels > 0 {
					t.PCM.Bits = each / t.Channels * 8
				}
			case "alaw", "ulaw":
				t.Codec, t.PCM = "pcm", PCM{Bits: 8, Law: format[0]}
			case "aac ":
				t.Codec = "aac"
			case "opus":
				t.Codec = "opus"
			case "ac-3", "ec-3", "alac":
				t.Codec = format
			case ".mp1", ".mp2", ".mp3":
				t.Codec = "mp3"
			default:
				t.Codec = format
			}
		case "kuki":
			if length > 1<<20 {
				return false, ErrDamaged
			}
			d := append([]byte(nil), b.view(at, int(length))...)
			if t.Codec == "aac" && len(d) > 0 && d[0] == 3 {
				(&mp4Track{Track: t}).descriptors(d)
			} else if t.Codec != "opus" {
				t.Config = d
			}
		case "pakt":
			if length > 64<<20 {
				return false, ErrDamaged
			}
			table = append([]byte(nil), b.view(at, int(length))...)
		case "data":
			from, to = at+4, at+length
		}
		at += length
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if t.Codec == "pcm" {
		return f.steady(t, from, to)
	}
	if t.Codec == "opus" {
		// Its own way of saying how it begins isn't written down anywhere.
		t.Config = []byte{1, byte(t.Channels), 0, 0, 0x80, 0xbb, 0, 0, 0, 0, 0}
		t.Rate = 48000
	}
	if t.Rate <= 0 || from == 0 || to <= from {
		return false, fmt.Errorf("%w: a CAF file without sound", ErrDamaged)
	}
	next := func() int { // a number in bytes of 7 bits
		v := 0
		for len(table) > 0 {
			x := table[0]
			table = table[1:]
			if v = v<<7 | int(x&127); x < 128 {
				break
			}
		}
		return v
	}
	early, valid := int64(0), int64(0)
	if len(table) >= 24 {
		valid, early = int64(binary.BigEndian.Uint64(table[8:])), int64(binary.BigEndian.Uint32(table[16:]))
		table = table[24:]
	} else if each == 0 {
		return false, fmt.Errorf("%w: a CAF file without its table of packets", ErrDamaged)
	}
	total := -early
	for at := from; at < to && (each > 0 || len(table) > 0); {
		n, samples := each, perPacket
		if n == 0 {
			n = next()
		}
		if samples == 0 {
			samples = next()
		}
		if n <= 0 || int64(n) > to-at {
			break
		}
		t.samples = append(t.samples, Sample{At: float64(total) / float64(t.Rate), Offset: at, Size: int32(n), Key: true})
		at += int64(n)
		total += int64(samples)
	}
	if len(t.samples) == 0 {
		return false, ErrDamaged
	}
	t.index()
	if t.End = float64(total) / float64(t.Rate); valid > 0 {
		t.End = min(t.End, float64(valid)/float64(t.Rate))
	}
	f.sound(t)
	return true, nil
}
