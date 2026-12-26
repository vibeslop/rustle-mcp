package container

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec/h264"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg4"
)

// AVI, Windows's first video format, and OpenDML's extension of it past 2 GB. Pieces of a
// track have no times: the nth picture is shown n frames in.

type avi struct{ indexed }

type aviTrack struct {
	*Track
	// frame is how long a picture lasts, or, for sound, a unit of the stream's clock.
	frame float64
	late  float64
	speed int
	// variable is sound with one packet to a piece.
	variable bool
	index    int64 // of the track's own index
}

func openAVI(ctx context.Context, f *File, head []byte) (bool, error) {
	if string(head[:4]) != "RIFF" || string(head[8:12]) != "AVI " {
		return false, nil
	}
	size := f.reader.Size()
	b := &buffered{ctx: ctx, r: f.reader, ahead: 64 << 10}
	u32 := binary.LittleEndian.Uint32
	var tracks []*aviTrack
	var movies [][2]int64
	old := int64(0) // where the index at the end is
	header := func(at, end int64) error {
		d := slices.Clone(b.view(at, int(min(end-at, 4<<20))))
		return riff(d, func(id string, strl []byte) error {
			if id != "LISTstrl" {
				return nil
			}
			t := &aviTrack{Track: &Track{Aspect: [2]int{1, 1}, number: uint32(len(tracks))}}
			tracks = append(tracks, t)
			var strh []byte
			return riff(strl, func(id string, d []byte) error {
				switch id {
				case "strh":
					if len(d) < 48 {
						return fmt.Errorf("%w: a stream header is cut short", ErrDamaged)
					}
					strh = d
					if rate := u32(d[24:]); rate > 0 {
						t.frame = float64(u32(d[20:])) / float64(rate)
					}
					t.late = float64(u32(d[28:])) * t.frame
				case "strf":
					if strh == nil {
						return nil
					}
					switch string(strh[:4]) {
					case "vids":
						t.Kind = Video
						if t.frame > 0 {
							t.FPS = 1 / t.frame
						}
						t.Peak = t.FPS
						err := t.picture(d)
						if t.Codec == "h264" || t.Codec == "mpeg4" || t.Codec == "mpeg2video" {
							t.Aspect = [2]int{} // Only the pictures know.
						}
						return err
					case "auds":
						t.Kind = Audio
						var err error
						_, t.speed, err = t.wave(d, binary.LittleEndian)
						t.variable = u32(strh[44:]) == 0
						if t.variable && t.Codec == "aac" {
							t.Stream = false
						}
						return err
					default:
						t.Codec = "" // Subtitles, or the MIDI of a game.
					}
				case "indx":
					if len(d) >= 24 && d[3] == 0 {
						t.index = -1
						t.prefix = d // Until it is read below.
					}
				}
				return nil
			})
		})
	}
	for at := int64(0); at+12 <= size; {
		h := b.view(at, 12)
		if len(h) < 12 {
			break
		}
		id, length := string(h[:4]), int64(u32(h[4:]))
		end := min(size, at+8+length)
		switch {
		case id == "RIFF":
			at += 12 // Step inside.
			continue
		case id == "LIST" && string(h[8:]) == "hdrl":
			if err := header(at+12, end); err != nil {
				return false, err
			}
		case id == "LIST" && string(h[8:]) == "movi":
			// A recording that broke off never got its size written.
			if length == 0 {
				end = size
			}
			movies = append(movies, [2]int64{at + 8, end})
		case id == "idx1":
			old = at
		}
		at = end + (end-at)&1
	}
	if len(tracks) == 0 || len(movies) == 0 {
		return false, fmt.Errorf("%w: an AVI without its header or pictures", ErrDamaged)
	}
	x := &aviIndex{f: f, b: b, tracks: tracks}
	for i, t := range tracks {
		if t.index < 0 {
			super := t.prefix
			t.prefix = nil
			x.super(i, super)
		}
	}
	for _, t := range tracks {
		if t.samples == nil && t.Codec != "" {
			if old > 0 {
				x.old(old, movies[0][0])
			}
			break
		}
	}
	missing := false
	for _, t := range tracks {
		missing = missing || t.samples == nil && t.Kind == Video && t.Codec != ""
	}
	if missing {
		for _, m := range movies {
			x.walk(m[0]+4, m[1])
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for _, t := range tracks {
		if t.Codec == "" || len(t.samples) == 0 {
			continue
		}
		t.clock()
		f.Tracks = append(f.Tracks, t.Track)
		f.Duration = max(f.Duration, t.End)
	}
	f.format = &avi{indexed{f.reader}}
	return true, nil
}

// riff calls each for the chunks in d, with the kind of a list behind "LIST".
func riff(d []byte, each func(id string, body []byte) error) error {
	for len(d) >= 8 {
		id, length := string(d[:4]), int64(binary.LittleEndian.Uint32(d[4:]))
		body := d[8:min(int64(len(d)), 8+length)]
		d = d[min(int64(len(d)), 8+length+length&1):]
		if id == "LIST" {
			if len(body) < 4 {
				continue
			}
			id, body = id+string(body[:4]), body[4:]
		}
		if err := each(id, body); err != nil {
			return err
		}
	}
	return nil
}

type aviIndex struct {
	f      *File
	b      *buffered
	tracks []*aviTrack
}

// piece notes a piece of a track.
func (x *aviIndex) piece(track int, offset, size int64, key bool) {
	if track < 0 || track >= len(x.tracks) || offset < 0 || offset+size > x.f.reader.Size() {
		return
	}
	t := x.tracks[track]
	t.samples = append(t.samples, Sample{Offset: offset, Size: int32(size), Key: key || t.Kind == Audio})
}

// super reads OpenDML's index of indexes.
func (x *aviIndex) super(track int, d []byte) {
	count := int(binary.LittleEndian.Uint32(d[4:]))
	for i := 0; i < count && 24+16*(i+1) <= len(d); i++ {
		e := d[24+16*i:]
		at, size := int64(binary.LittleEndian.Uint64(e)), int(binary.LittleEndian.Uint32(e[8:]))
		h := slices.Clone(x.b.view(at, min(size, 64<<20)))
		if len(h) < 32 || h[11] != 1 {
			continue
		}
		base, step := int64(binary.LittleEndian.Uint64(h[20:])), 4*int(binary.LittleEndian.Uint16(h[8:]))
		if step < 8 {
			continue
		}
		n := int(binary.LittleEndian.Uint32(h[12:]))
		for k := 0; k < n && 32+step*(k+1) <= len(h); k++ {
			e := h[32+step*k:]
			size := binary.LittleEndian.Uint32(e[4:])
			x.piece(track, base+int64(binary.LittleEndian.Uint32(e)), int64(size&^(1<<31)), size>>31 == 0)
		}
	}
}

// old reads the index at the end of a file. Its places count from the pictures' list, or,
// as some programs write it, from the file's start.
func (x *aviIndex) old(at, movie int64) {
	h := x.b.view(at, 8)
	if len(h) < 8 {
		return
	}
	d := slices.Clone(x.b.view(at+8, int(min(binary.LittleEndian.Uint32(h[4:]), 256<<20))))
	base := int64(-1)
	for ; len(d) >= 16; d = d[16:] {
		track := digits(d)
		if track < 0 {
			continue
		}
		offset, size := int64(binary.LittleEndian.Uint32(d[8:])), int64(binary.LittleEndian.Uint32(d[12:]))
		if base < 0 {
			base = movie
			if h := x.b.view(offset, 4); len(h) == 4 && string(h) == string(d[:4]) {
				base = 0
			}
		}
		x.piece(track, base+offset+8, size, d[4]&0x10 != 0)
	}
}

// walk goes through the pieces themselves, for a file without an index.
func (x *aviIndex) walk(at, end int64) {
	for _, t := range x.tracks {
		if t.Kind == Audio {
			t.samples = nil
		}
	}
	x.b.ahead = 4096
	for at+8 <= end {
		h := x.b.view(at, 12)
		if len(h) < 8 {
			return
		}
		size := int64(binary.LittleEndian.Uint32(h[4:]))
		if string(h[:4]) == "LIST" {
			at += 12
			continue
		}
		if track := digits(h); track >= 0 && track < len(x.tracks) {
			// Without the index's mark, a keyframe is told by what it says of itself.
			t := x.tracks[track]
			x.piece(track, at+8, size, t.Kind == Video && keyframe(t.Codec, x.b.view(at+8, int(min(size, 512)))))
		}
		at += 8 + size + size&1
	}
}

// digits is the track a piece's name begins with, -1 for none.
func digits(id []byte) int {
	if id[0] < '0' || id[0] > '9' || id[1] < '0' || id[1] > '9' || id[2] == 'i' && id[3] == 'x' {
		return -1
	}
	return int(id[0]-'0')*10 + int(id[1]-'0')
}

// keyframe is whether decoding can start at a picture, from its first bytes.
func keyframe(codec string, d []byte) bool {
	switch codec {
	case "h264", "hevc", "mpeg2video":
		return opensWithSet(codec, d)
	case "mpeg4":
		return mpeg4.Kind(d) == 'I'
	case "vp8":
		return len(d) > 0 && d[0]&1 == 0
	}
	return true
}

// clock gives the pieces their times.
func (t *aviTrack) clock() {
	at := t.late
	if t.Kind == Video || t.variable {
		kept := t.samples[:0]
		for _, s := range t.samples {
			// An empty piece is a dropped frame: the one before stays on.
			if s.At = at; s.Size > 0 {
				kept = append(kept, s)
			}
			at += t.frame
		}
		t.samples = kept
	} else {
		speed := float64(t.speed)
		if speed <= 0 {
			speed = math.Inf(1)
		}
		for i := range t.samples {
			t.samples[i].At = at
			at += float64(t.samples[i].Size) / speed
		}
	}
	t.Track.index()
	t.End = at
	if t.Kind == Audio {
		t.split()
	}
}

// split cuts the pieces of a file that holds all its sound in a few.
func (t *aviTrack) split() {
	const most = 1 << 20
	unit := int32(1)
	if t.Codec == "pcm" {
		unit = int32(max(1, t.Channels*t.PCM.Bits/8))
	} else if !t.Stream {
		return
	}
	var out []Sample
	for _, s := range t.samples {
		for s.Size > most {
			head := s
			head.Size = most / unit * unit
			out = append(out, head)
			s.Offset += int64(head.Size)
			s.Size -= head.Size
			s.At += float64(head.Size) / float64(max(1, t.speed))
		}
		out = append(out, s)
	}
	t.samples = out
	t.keys = t.keys[:0]
	for i := range out {
		t.keys = append(t.keys, int32(i))
	}
}

// span puts the pictures in the order they are shown in, which takes a look into them: a
// file says only which comes when in decoding order.
func (x *avi) span(ctx context.Context, t *Track, from, to float64) ([]Sample, error) {
	if t.Kind == Audio || (t.Codec != "h264" && t.Codec != "mpeg4") {
		return x.indexed.span(ctx, t, from, to)
	}
	// Pictures move by a few places, so a little more on both sides is looked at.
	const around = 8
	frame := 1 / max(1, t.FPS)
	first, last := t.reach(from, to+around*frame)
	if first < 0 {
		return nil, nil
	}
	samples := slices.Clone(t.samples[first : last+1])
	heads := slices.Clone(samples)
	for i := range heads {
		heads[i].Size = min(heads[i].Size, 2048)
	}
	data, err := loadRuns(ctx, x.reader, nil, heads)
	if err != nil {
		return nil, err
	}
	places := make([]int, len(samples)) // the picture shown at each time
	for i := range places {
		places[i] = i
	}
	if t.Codec == "h264" {
		order := h264.Order(t.Config)
		orders := make([]int64, len(samples))
		round := int64(0)
		for i, d := range data {
			o, fresh := order(d)
			if fresh || samples[i].Key {
				round++
			}
			orders[i] = round<<40 + o
		}
		slices.SortStableFunc(places, func(a, b int) int { return int(min(1, max(-1, orders[a]-orders[b]))) })
	} else {
		// A picture that later ones between it and the one before refer to is shown after them.
		for i := 1; i < len(data); i++ {
			if mpeg4.Kind(data[i]) == 'B' {
				places[i-1], places[i] = places[i], places[i-1]
			}
		}
	}
	for at, i := range places {
		samples[i].At = t.samples[first+at].At
	}
	last = -1
	for i, s := range samples {
		if s.At <= max(to, samples[0].At) {
			last = i
		}
	}
	return samples[:last+1], nil
}
