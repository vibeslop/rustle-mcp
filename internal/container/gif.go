package container

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
)

// Animated GIFs. Each picture is drawn over the one before, so only the first stands alone.

func openGIF(ctx context.Context, f *File, head []byte) (bool, error) {
	if !bytes.HasPrefix(head, []byte("GIF8")) {
		return false, nil
	}
	size := f.reader.Size()
	b := &buffered{ctx: ctx, r: f.reader, ahead: 256 << 10}
	u16 := func(d []byte) int { return int(binary.LittleEndian.Uint16(d)) }
	t := &Track{Codec: "gif", Width: u16(head[6:]), Height: u16(head[8:]), Aspect: [2]int{1, 1}}
	colors := func(flags byte) int64 {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	at := 13 + colors(head[10])
	// The screen's size and colors, which every picture needs.
	t.Config = bytes.Clone(b.view(0, int(at)))
	blocks := func(at int64) int64 { // past a chain of blocks of 255 bytes at most
		for {
			n := b.view(at, 1)
			if len(n) == 0 {
				return size
			}
			at += 1 + int64(n[0])
			if n[0] == 0 {
				return at
			}
		}
	}
	// A picture's own settings come in a block ahead of it.
	from, wait := int64(-1), 0
	clock := 0.0
	for at < size {
		h := b.view(at, 10)
		if len(h) < 2 {
			break
		}
		if h[0] == 0x21 {
			if h[1] == 0xf9 && len(h) >= 8 {
				from, wait = at, u16(h[4:])
			}
			at = blocks(at + 2)
			continue
		}
		if h[0] != 0x2c || len(h) < 10 {
			break
		}
		if from < 0 {
			from = at
		}
		at = blocks(at + 10 + colors(h[9]) + 1)
		if at > size {
			break
		}
		t.samples = append(t.samples, Sample{At: clock, Offset: from, Size: int32(at - from), Key: len(t.samples) == 0})
		// Browsers give a picture without a time of its own a tenth of a second.
		if wait < 2 {
			wait = 10
		}
		clock += float64(wait) / 100
		from, wait = -1, 0
	}
	if len(t.samples) == 0 {
		return false, fmt.Errorf("%w: a GIF without a picture", ErrDamaged)
	}
	t.index()
	t.End = clock
	t.FPS = float64(len(t.samples)) / clock
	t.Peak = t.FPS
	if s := shortest(t.samples); s > 0 {
		t.Peak = 1 / s
	}
	f.Tracks, f.Duration, f.format = []*Track{t}, clock, indexed{f.reader}
	return true, ctx.Err()
}
