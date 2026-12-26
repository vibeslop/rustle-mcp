package container

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
)

// MPEG program streams (ISO/IEC 13818-1 and 11172-1): DVDs, and .mpg files of cameras and
// capture cards. Like a transport stream it has no index. Packets hold up to 64 kB of one
// track, cut anywhere, so a picture is found by the start code in front of it.

type program struct{ reader Reader }

const (
	mpegPicture  = 0x00
	mpegSequence = 0xb3
	mpegGroup    = 0xb8
)

// found is a picture, or a packet of sound, as a part of the file has it.
type found struct {
	Sample
	pts int64 // -1 where the file doesn't say
	// place is its number in display order from the last group's first picture.
	place int
}

func openPS(ctx context.Context, f *File, head []byte) (bool, error) {
	if !bytes.HasPrefix(head, []byte{0, 0, 1, 0xba}) {
		return false, nil
	}
	x := &program{f.reader}
	tracks, fps, err := x.scan(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range tracks {
		if len(t.samples) == 0 {
			continue
		}
		if t.Kind == Video {
			t.FPS, t.Peak = fps, fps
		}
		t.index()
		if t.Kind == Video && fps > 0 {
			t.End += 1 / fps
		}
		f.Tracks = append(f.Tracks, t)
	}
	if len(f.Tracks) == 0 {
		return false, fmt.Errorf("%w: an MPEG file without pictures or sound Rustle knows", ErrUnknown)
	}
	f.align()
	for _, t := range f.Tracks {
		f.Duration = max(f.Duration, t.End)
	}
	f.format = x
	return true, nil
}

// packet is a program stream's: which track it is of, its time and where its data lies.
type psPacket struct {
	id         int // of the stream, or 0x1000 plus a private stream's own
	pts        int64
	start, end int
}

// psNext is the first packet at or after b[at:]; next is where to go on, -1 at the end of
// what is there.
func psNext(b []byte, at int) (p psPacket, next int) {
	for {
		i := bytes.Index(b[at:], []byte{0, 0, 1})
		if i < 0 || at+i+20 > len(b) {
			return p, -1
		}
		at += i
		switch id := int(b[at+3]); {
		case id == 0xba:
			at += 12
		case id < 0xba:
			at += 3 // No packet: we are inside one.
		default:
			end := at + 6 + int(b[at+4])<<8 + int(b[at+5])
			p = psPacket{id: id, pts: -1, end: end}
			if id != 0xbd && (id < 0xc0 || id > 0xef) {
				if at = end; at > len(b) {
					return p, -1
				}
				continue
			}
			if end > len(b) {
				return p, -1
			}
			h := b[at+6 : end]
			if len(h) > 3 && h[0]&0xc0 == 0x80 {
				p.pts, _, _ = pes(append(slices.Clone(b[at:at+6]), h[:min(len(h), 32)]...))
				p.start = min(end, at+9+int(h[2]))
			} else {
				// MPEG-1: stuffing, a buffer size, and the time in the same five bytes.
				i := 0
				for i < len(h) && h[i] == 0xff {
					i++
				}
				if i+2 <= len(h) && h[i]&0xc0 == 0x40 {
					i += 2
				}
				if i+5 <= len(h) && h[i]&0xe0 == 0x20 {
					s := h[i:]
					p.pts = int64(s[0]>>1&7)<<30 | int64(s[1])<<22 | int64(s[2]>>1)<<15 | int64(s[3])<<7 | int64(s[4]>>1)
					if i += 5; s[0]&0x10 != 0 {
						i += 5
					}
				} else {
					i++
				}
				p.start = min(end, at+6+i)
			}
			if id == 0xbd && p.start < end {
				p.id = 0x1000 | int(b[p.start])
				if p.start += 4; p.id&0xf0 == 0xa0 {
					p.start += 3 // DVD's plain samples have a longer header.
				}
				p.start = min(p.start, end)
			}
			return p, end
		}
	}
}

// scan notes every picture and packet of sound.
func (x *program) scan(ctx context.Context) ([]*Track, float64, error) {
	size := x.reader.Size()
	const part = 16 << 20
	count := int((size + part - 1) / part)
	type result struct {
		at   map[int][]found
		fps  float64
		seen *Track
		err  error
	}
	results := make([]result, count)
	parts := make(chan int, count)
	for i := range count {
		parts <- i
	}
	close(parts)
	var wait sync.WaitGroup
	for range min(count, runtime.GOMAXPROCS(0), 8) {
		wait.Go(func() {
			for i := range parts {
				from := int64(i) * part
				// A packet that begins in this part is read to its end.
				b := make([]byte, min(part+128<<10, size-from))
				if n, err := x.reader.ReadAt(ctx, b, from); n < len(b) {
					results[i].err = err
					return
				}
				r := &results[i]
				r.seen = &Track{Codec: "mpeg2video"}
				r.at = x.part(b, from, i > 0, r.seen)
				r.fps = r.seen.FPS
			}
		})
	}
	wait.Wait()
	video := &Track{Codec: "mpeg2video"}
	all := map[int][]found{}
	for _, r := range results {
		if r.err != nil {
			return nil, 0, r.err
		}
		if r.seen != nil && video.FPS == 0 {
			video = r.seen
		}
		for id, f := range r.at {
			all[id] = append(all[id], f...)
		}
	}
	fps := video.FPS
	if fps == 0 {
		fps = 25
	}
	var tracks []*Track
	ids := make([]int, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int) int { return cmp.Compare(psRank(a), psRank(b)) })
	for _, id := range ids {
		t := &Track{Kind: Audio, number: uint32(id), Stream: true}
		switch {
		case id >= 0xe0 && id < 0x1000:
			*t = *video
			t.number = uint32(id)
		case id < 0x1000:
			t.Codec = "mp3"
		case id&0xf8 == 0x80:
			t.Codec = "ac-3"
		case id&0xf8 == 0x88:
			t.Codec = "DTS"
		case id&0xf8 == 0xa0:
			t.Codec, t.Rate, t.Channels, t.PCM = "pcm", 48000, 2, PCM{Bits: 16, Big: true}
		default:
			continue // A DVD's subtitles.
		}
		t.samples = timed(all[id], fps)
		if t.Kind == Audio {
			x.describe(ctx, t)
		}
		tracks = append(tracks, t)
	}
	return tracks, fps, nil
}

// psRank puts pictures first.
func psRank(id int) int {
	if id >= 0xe0 && id < 0x1000 {
		return id - 0x1000
	}
	return id
}

// describe reads the rate and channels from the first packet of sound.
func (x *program) describe(ctx context.Context, t *Track) {
	data, err := x.load(ctx, t, t.samples[:1])
	if err != nil || t.Codec != "mp3" {
		return
	}
	for i := range data[0] {
		if size, _, rate, channels := MPEGFrame(data[0][i:]); size > 0 {
			t.Rate, t.Channels = rate, channels
			return
		}
	}
}

// part finds what begins in one part of the file. A part but the first begins inside a
// packet, so it is taken from the first pack header on, where every writer starts afresh.
func (x *program) part(b []byte, from int64, inside bool, seen *Track) map[int][]found {
	const part = 16 << 20
	out := map[int][]found{}
	at := 0
	if inside {
		for {
			i := bytes.Index(b[at:], []byte{0, 0, 1, 0xba})
			if i < 0 {
				return out
			}
			at += i
			// Those four bytes can turn up in data; a packet behind them can't.
			next := at + 14
			if next+4 < len(b) && b[at+4]&0xc0 == 0x40 {
				next += int(b[at+13] & 7)
			} else {
				next = at + 12
			}
			if next+4 > len(b) || b[next] == 0 && b[next+1] == 0 && b[next+2] == 1 {
				break
			}
			at += 4
		}
	}
	v := &opening{seen: seen}
	for {
		p, next := psNext(b, at)
		if next < 0 {
			break
		}
		at = next
		if p.start >= part {
			// It belongs to the next part, unless no pack header came since.
			if begin := bytes.Index(b[min(part, len(b)):], []byte{0, 0, 1, 0xba}); begin >= 0 && p.start >= part+begin {
				break
			}
		}
		data := b[p.start:p.end]
		if p.id < 0xe0 || p.id >= 0x1000 {
			if p.pts >= 0 || len(out[p.id]) == 0 {
				out[p.id] = append(out[p.id], found{Sample: Sample{Offset: from + int64(p.start), Key: true, rest: uint16(len(data))}, pts: p.pts})
			}
		} else if v.id == 0 || v.id == p.id { // A file with two videos shows its first.
			v.id = p.id
			v.packet(data, from+int64(p.start), p.pts)
		}
	}
	if v.id != 0 {
		out[v.id] = v.out
	}
	return out
}

// opening finds where pictures begin in the packets of a track. What decoding one takes
// begins with the headers of its sequence and group, if it has them.
type opening struct {
	id   int
	seen *Track
	out  []found
	next found
	// begun is whether next has begun, and key whether a sequence header came with it.
	begun, key bool
	// carry is the end of the packet before, where a start code may be cut in two, which
	// ends at end and had the time pts, unless a picture has taken it.
	carry []byte
	end   int64
	pts   int64
}

func (v *opening) packet(data []byte, offset, pts int64) {
	const header = 8 // a start code and what is read behind it
	n := len(v.carry)
	d := data
	if n > 0 {
		d = append(slices.Clone(v.carry), data...)
	}
	i := 0
	for i+header <= len(d) {
		k := bytes.Index(d[i:], []byte{0, 0, 1})
		if k < 0 {
			i = max(i, len(d)-2)
			break
		}
		if i += k; i+header > len(d) {
			break
		}
		code := d[i+3]
		if code != mpegPicture && code != mpegSequence && code != mpegGroup {
			i += 3
			continue
		}
		if !v.begun {
			v.begun = true
			if i < n {
				v.next = found{Sample: Sample{Offset: v.end - int64(n-i), rest: uint16(n - i)}, pts: v.pts}
				v.pts = -1
			} else {
				v.next = found{Sample: Sample{Offset: offset + int64(i-n), rest: uint16(len(d) - i)}, pts: pts}
				pts = -1
			}
		}
		switch h := d[i+4:]; code {
		case mpegSequence:
			v.key = true
			if rate := int(h[3] & 15); v.seen.FPS == 0 && rate > 0 && rate < 9 {
				v.seen.FPS = [...]float64{24000. / 1001, 24, 25, 30000. / 1001, 30, 50, 60000. / 1001, 60}[rate-1]
			}
		case mpegPicture:
			v.next.place = int(h[0])<<2 | int(h[1]>>6)
			v.next.Key = v.key
			// The second field of a frame has the number of the first, and stays with it.
			if n := len(v.out); n == 0 || v.key || v.out[n-1].place != v.next.place {
				v.out = append(v.out, v.next)
			}
			v.begun, v.key = false, false
		}
		i += 4
	}
	i = max(i, len(d)-header+1)
	if i < n { // A packet of a few bytes: its own carry would reach over two.
		i = n
	}
	v.carry = append(v.carry[:0], d[min(i, len(d)):]...)
	v.end, v.pts = offset+int64(len(data)), pts
}

// timed gives samples their times. Pictures without one get it from their place in the
// group, which a picture with one shows the beginning of.
func timed(all []found, fps float64) []Sample {
	out := make([]Sample, 0, len(all))
	base, wrapped := math.NaN(), 0.0
	last := math.NaN()
	for from := 0; from < len(all); {
		to := from + 1
		for to < len(all) && !all[to].Key {
			to++
		}
		group := all[from:to]
		count := 0
		for _, f := range group {
			count = max(count, f.place+1)
			if f.pts >= 0 {
				at := float64(f.pts)/90000 + wrapped
				if at < last-(1<<32)/90000. {
					wrapped += (1 << 33) / 90000.
					at += (1 << 33) / 90000.
				}
				last = at
				base = at - float64(f.place)/fps
			}
		}
		if math.IsNaN(base) {
			base = 0
		}
		for _, f := range group {
			f.At = base + float64(f.place)/fps
			if f.pts >= 0 {
				f.At = float64(f.pts)/90000 + wrapped
			}
			out = append(out, f.Sample)
		}
		base += float64(count) / fps
		from = to
	}
	// Each lasts to where the next of its track begins; its packets are picked out in load.
	for i := range out {
		end := int64(math.MaxInt64)
		if i+1 < len(out) {
			end = out[i+1].Offset
		}
		out[i].Size = int32(min(end-out[i].Offset, 8<<20))
	}
	return out
}

func (x *program) span(ctx context.Context, t *Track, from, to float64) ([]Sample, error) {
	return indexed{}.span(ctx, t, from, to)
}

// load gathers samples from their packets.
func (x *program) load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error) {
	samples = slices.Clone(samples)
	for i := range samples {
		// The last picture of the file has no next.
		samples[i].Size = int32(min(int64(samples[i].Size), x.reader.Size()-samples[i].Offset))
	}
	blocks, err := loadRuns(ctx, x.reader, nil, samples)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(samples))
	for i, block := range blocks {
		rest := min(len(block), int(samples[i].rest))
		data := slices.Clone(block[:rest])
		for at := rest; ; {
			p, next := psNext(block, at)
			if next < 0 {
				// The last packet is cut short, where the next sample begins in it.
				data = append(data, x.tail(block, at, int(t.number))...)
				break
			}
			if at = next; p.id == int(t.number) {
				data = append(data, block[p.start:p.end]...)
			}
		}
		out[i] = data
	}
	return out, nil
}

// tail is what the block has of a packet that goes on past its end.
func (x *program) tail(block []byte, at, id int) []byte {
	for {
		i := bytes.Index(block[at:], []byte{0, 0, 1})
		if i < 0 || at+i+9 > len(block) {
			return nil
		}
		at += i
		if kind := int(block[at+3]); kind == 0xba {
			at += 12
			continue
		} else if kind < 0xba {
			at += 3
			continue
		}
		end := at + 6 + int(block[at+4])<<8 + int(block[at+5])
		if end <= len(block) {
			at = end
			continue
		}
		whole := append(slices.Clone(block[at:]), make([]byte, end-len(block)+32)...)
		p, next := psNext(whole, 0)
		if next < 0 || p.id != id || at+p.start >= len(block) {
			return nil
		}
		return block[at+p.start:]
	}
}
