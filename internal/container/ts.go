package container

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"runtime"
	"sync"
)

// MPEG transport streams (ISO/IEC 13818-1): what HLS, broadcasts and many cameras write. A
// stream is 188-byte packets with no index, each belonging to one track, so the file is read
// through once, by several goroutines, to note where each picture starts.

const tsPacket = 188

// tsStep is the distance between packets, 188 bytes or, on Blu-ray and from cameras, 192,
// and where the first starts; 0 when data is no transport stream.
func tsStep(head []byte) (step, first int) {
	for _, step := range []int{tsPacket, 192, 204} {
		for first := range step {
			count := 0
			for at := first; at < len(head) && head[at] == 0x47; at += step {
				count++
			}
			if need := min(5, (len(head)-first)/step); need >= 2 && count >= need {
				return step, first
			}
		}
	}
	return 0, 0
}

type transport struct {
	reader Reader
	step   int
}

// tsPayload is what a packet carries for its track.
func tsPayload(p []byte) (pid int, starts, random bool, payload []byte) {
	if p[0] != 0x47 || p[1]&0x80 != 0 {
		return -1, false, false, nil
	}
	pid = int(p[1]&0x1f)<<8 | int(p[2])
	starts = p[1]&0x40 != 0
	at := 4
	if p[3]&0x20 != 0 {
		if p[4] > 0 {
			random = p[5]&0x40 != 0
		}
		at += 1 + int(p[4])
	}
	if p[3]&0x10 == 0 || at >= tsPacket {
		return pid, starts, random, nil
	}
	return pid, starts, random, p[at:tsPacket]
}

// pes takes the header off the start of a frame: its two times, -1 when absent, and its data.
func pes(p []byte) (pts, dts int64, data []byte) {
	if len(p) < 9 || p[0] != 0 || p[1] != 0 || p[2] != 1 {
		return -1, -1, nil
	}
	stamp := func(b []byte) int64 {
		return int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
	}
	pts, dts = -1, -1
	if p[7]&0x80 != 0 && len(p) >= 14 {
		pts = stamp(p[9:])
		dts = pts
		if p[7]&0x40 != 0 && len(p) >= 19 {
			dts = stamp(p[14:])
		}
	}
	return pts, dts, p[min(len(p), 9+int(p[8])):]
}

func openTS(ctx context.Context, f *File, head []byte) (bool, error) {
	step, first := tsStep(head)
	if step == 0 {
		return false, nil
	}
	x := &transport{reader: f.reader, step: step}
	tracks, err := x.tracks(ctx, first)
	if err != nil {
		return false, err
	}
	if len(tracks) == 0 {
		return false, fmt.Errorf("%w: it names no tracks", ErrDamaged)
	}
	if err := x.scan(ctx, first, tracks); err != nil {
		return false, err
	}
	for _, t := range tracks {
		if len(t.samples) > 0 {
			f.Tracks = append(f.Tracks, t)
		}
	}
	for _, t := range f.Tracks {
		t.index()
		if t.Kind == Video && len(t.samples) > 1 {
			t.FPS = float64(len(t.samples)-1) / max(1e-3, t.End-t.Start)
			t.End += 1 / t.FPS
			t.Peak = t.FPS
			if s := shortest(t.samples); s > 0 {
				t.Peak = 1 / s
			}
		}
	}
	f.align()
	for _, t := range f.Tracks {
		f.Duration = max(f.Duration, t.End)
	}
	f.format = x
	return true, nil
}

// shortest is the least time between two frames shown one after the other.
func shortest(samples []Sample) float64 {
	// Frames shown in turn are decoded within a few places of each other.
	least := math.Inf(1)
	for i := range samples {
		next := math.Inf(1)
		for j := max(0, i-16); j < min(len(samples), i+16); j++ {
			if d := samples[j].At - samples[i].At; d > 0.0005 {
				next = min(next, d)
			}
		}
		least = min(least, next)
	}
	if math.IsInf(least, 1) {
		return 0
	}
	return least
}

// tracks reads the tables near the start of the file that say which packets are what.
func (x *transport) tracks(ctx context.Context, first int) ([]*Track, error) {
	block := make([]byte, min(4<<20, x.reader.Size()))
	n, err := x.reader.ReadAt(ctx, block, 0)
	if n < len(block) {
		return nil, err
	}
	table := -1
	// A table can span packets.
	var section []byte
	for at := first; at+tsPacket <= n; at += x.step {
		pid, starts, _, payload := tsPayload(block[at:])
		if len(payload) == 0 || (pid != 0 && pid != table) {
			continue
		}
		if starts {
			if int(payload[0])+1 >= len(payload) {
				continue
			}
			section = append(section[:0], payload[1+int(payload[0]):]...)
		} else {
			section = append(section, payload...)
		}
		if len(section) < 3 {
			continue
		}
		length := 3 + (int(section[1]&0xf)<<8 | int(section[2]))
		if len(section) < length || length < 12 {
			continue
		}
		body := section[8 : length-4]
		if pid == 0 {
			for ; len(body) >= 4; body = body[4:] {
				if body[0]|body[1] != 0 { // Program 0 is the network's.
					table = int(body[2]&0x1f)<<8 | int(body[3])
					break
				}
			}
			continue
		}
		var tracks []*Track
		skip := 4 + (int(body[2]&0xf)<<8 | int(body[3]))
		for body = body[min(len(body), skip):]; len(body) >= 5; {
			t := &Track{number: uint32(body[1]&0x1f)<<8 | uint32(body[2])}
			info := 5 + (int(body[3]&0xf)<<8 | int(body[4]))
			extra := body[5:min(len(body), info)]
			known := true
			switch body[0] {
			case 0x1b:
				t.Codec = "h264"
			case 0x24:
				t.Codec = "hevc"
			case 0x01, 0x02:
				t.Codec = "mpeg2video"
			case 0x10:
				t.Codec = "mpeg4"
			case 0x0f, 0x11: // ADTS and LATM, which the decoder tells apart
				t.Kind, t.Codec, t.Stream = Audio, "aac", true
			case 0x03, 0x04:
				t.Kind, t.Codec, t.Stream = Audio, "mp3", true
			case 0x81:
				t.Kind, t.Codec, t.Stream = Audio, "ac-3", true
			case 0x87:
				t.Kind, t.Codec, t.Stream = Audio, "ec-3", true
			case 0x06:
				known = bytes.Contains(extra, []byte("Opus")) || bytes.Contains(extra, []byte("HEVC")) || bytes.Contains(extra, []byte{0x6a})
				switch {
				case bytes.Contains(extra, []byte("HEVC")):
					t.Codec = "hevc"
				case bytes.Contains(extra, []byte("Opus")):
					t.Kind, t.Codec, t.Stream = Audio, "opus", true
					t.Config = opusOfTS(extra)
				default:
					t.Kind, t.Codec, t.Stream = Audio, "ac-3", true
				}
			default:
				known = false
			}
			if known {
				tracks = append(tracks, t)
			}
			body = body[min(len(body), info):]
		}
		return tracks, nil
	}
	return nil, nil
}

// opusOfTS makes the header Ogg and WebM carry, without its name, of the one byte MPEG-TS
// has for it, the number of channels; nil is stereo.
func opusOfTS(descriptors []byte) []byte {
	channels := 2
	for d := descriptors; len(d) >= 2; d = d[min(len(d), 2+int(d[1])):] {
		if d[0] == 0x7f && len(d) >= 4 && d[2] == 0x80 {
			channels = int(d[3])
		}
	}
	// The order Vorbis has, which Opus shares: how many streams, how many of them pairs, and
	// where each speaker's sound is.
	layouts := [...][]byte{1: {1, 0, 0}, 3: {2, 1, 0, 2, 1}, 4: {2, 2, 0, 1, 2, 3}, 5: {3, 2, 0, 4, 1, 2, 3},
		6: {4, 2, 0, 4, 1, 2, 3, 5}, 7: {4, 3, 0, 4, 1, 2, 3, 5, 6}, 8: {5, 3, 0, 6, 1, 2, 3, 4, 5, 7}}
	if channels >= len(layouts) || layouts[channels] == nil {
		return nil
	}
	return append([]byte{1, byte(channels), 0, 0, 0, 0, 0, 0, 0, 0, 1}, layouts[channels]...)
}

// OpusPackets splits what MPEG-TS holds of an Opus track: each packet comes behind a mark, its
// length and what to trim. The packets are pieces of data.
func OpusPackets(data []byte) (packets [][]byte) {
	for i := 0; i+2 < len(data); {
		if data[i] != 0x7f || data[i+1]&0xe0 != 0xe0 {
			i++
			continue
		}
		flags, at, length := data[i+1], i+2, 0
		for at < len(data) {
			b := int(data[at])
			at++
			length += b
			if b != 255 {
				break
			}
		}
		for _, trim := range []byte{0x10, 0x08} {
			if flags&trim != 0 {
				at += 2
			}
		}
		if flags&0x04 != 0 && at < len(data) {
			at += 1 + int(data[at])
		}
		if length == 0 || at+length > len(data) {
			i++
			continue
		}
		packets = append(packets, data[at:at+length])
		i = at + length
	}
	return packets
}

// start is where a frame begins, as scan notes it.
type start struct {
	offset   int64
	pts, dts int64
	key      bool
}

// scan notes every frame of the tracks.
func (x *transport) scan(ctx context.Context, first int, tracks []*Track) error {
	size := x.reader.Size()
	part := int64(16<<20/x.step) * int64(x.step)
	count := int((size - int64(first) + part - 1) / part)
	index := map[int]int{}
	for i, t := range tracks {
		index[int(t.number)] = i
	}
	found := make([][][]start, count)
	errs := make([]error, count)
	parts := make(chan int, count)
	for i := range count {
		parts <- i
	}
	close(parts)
	var wait sync.WaitGroup
	for range min(count, runtime.GOMAXPROCS(0), 8) {
		wait.Go(func() {
			var block []byte
			for i := range parts {
				from := int64(first) + int64(i)*part
				if block == nil {
					block = make([]byte, min(part, size-int64(first)))
				}
				b := block[:min(part, size-from)]
				if n, err := x.reader.ReadAt(ctx, b, from); n < len(b) {
					errs[i] = err
					return
				}
				found[i] = x.starts(b, from, tracks, index)
			}
		})
	}
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for k, t := range tracks {
		var last, wrapped int64 = -1, 0
		for _, f := range found {
			if f == nil {
				continue
			}
			for _, s := range f[k] {
				if s.pts < 0 {
					continue
				}
				// Times are 33 bits and start over after 26.5 hours, wherever the count began.
				if last >= 0 && last-s.dts > 1<<32 {
					wrapped += 1 << 33
				}
				last = s.dts
				pts := s.pts + wrapped
				if s.pts < s.dts-1<<32 {
					pts += 1 << 33
				}
				if n := len(t.samples); n > 0 {
					t.samples[n-1].Size = int32(min(math.MaxInt32, s.offset-t.samples[n-1].Offset))
				}
				t.samples = append(t.samples, Sample{At: float64(pts) / 90000, Offset: s.offset, Size: int32(min(math.MaxInt32, size-s.offset)),
					Key: s.key || t.Kind == Audio})
			}
		}
		// Pictures before the first keyframe can't be decoded.
		for i, s := range t.samples {
			if s.Key {
				t.samples = t.samples[i:]
				break
			}
		}
	}
	return nil
}

func (x *transport) starts(b []byte, from int64, tracks []*Track, index map[int]int) [][]start {
	out := make([][]start, len(tracks))
	for at := 0; at+tsPacket <= len(b); at += x.step {
		// Only the packets that begin a frame matter here.
		if b[at] != 0x47 || b[at+1]&0x40 == 0 {
			continue
		}
		pid, _, random, payload := tsPayload(b[at : at+tsPacket])
		k, ok := index[pid]
		if !ok {
			continue
		}
		pts, dts, data := pes(payload)
		if pts < 0 {
			continue
		}
		s := start{offset: from + int64(at), pts: pts, dts: dts, key: random}
		if tracks[k].Kind == Video {
			s.key = random || opensWithSet(tracks[k].Codec, data)
		}
		out[k] = append(out[k], s)
	}
	return out
}

// opensWithSet is whether a picture comes with a sequence parameter set, as every picture
// that decoding can start at does.
func opensWithSet(codec string, data []byte) bool {
	for i := 0; i+3 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 || data[i+2] != 1 {
			continue
		}
		if codec == "mpeg2video" && data[i+3] == mpegSequence {
			return true
		}
		if n := data[i+3]; (codec == "h264" && n&31 == 7) || (codec == "hevc" && n>>1&63 == 33) {
			return true
		}
	}
	return false
}

func (x *transport) span(ctx context.Context, t *Track, from, to float64) ([]Sample, error) {
	return indexed{}.span(ctx, t, from, to)
}

// load gathers each frame from its packets.
func (x *transport) load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error) {
	out := make([][]byte, len(samples))
	blocks, err := loadRuns(ctx, x.reader, nil, samples)
	if err != nil {
		return nil, err
	}
	for i, block := range blocks {
		data := make([]byte, 0, len(block))
		for at := 0; at+tsPacket <= len(block); at += x.step {
			pid, starts, _, payload := tsPayload(block[at : at+tsPacket])
			if pid != int(t.number) {
				continue
			}
			if starts {
				if at > 0 {
					break
				}
				_, _, payload = pes(payload)
			}
			data = append(data, payload...)
		}
		out[i] = data
	}
	return out, nil
}
