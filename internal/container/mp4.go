package container

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

// MP4, MOV, M4A and fragmented MP4 (ISO/IEC 14496-12 and -14, and QuickTime's variations).

type box struct {
	kind       string
	start, end int
}

// boxes calls each for the boxes in data[from:to], and stops at the first malformed one.
func boxes(data []byte, from, to int, each func(box) bool) {
	for at := from; at+8 <= to; {
		size := int(binary.BigEndian.Uint32(data[at:]))
		header := 8
		if size == 1 {
			if at+16 > to {
				return
			}
			size = int(binary.BigEndian.Uint64(data[at+8:]))
			header = 16
		} else if size == 0 {
			size = to - at
		}
		if size < header || size > to-at {
			return
		}
		if !each(box{kind: string(data[at+4 : at+8]), start: at + header, end: at + size}) {
			return
		}
		at += size
	}
}

func child(data []byte, parent *box, path ...string) *box {
	for _, kind := range path {
		if parent == nil {
			return nil
		}
		var found *box
		boxes(data, parent.start, parent.end, func(b box) bool {
			if b.kind == kind {
				found = &b
				return false
			}
			return true
		})
		parent = found
	}
	return parent
}

// limit is the largest index read; a day of video at 60 fps has about 150 MB.
const limit = 256 << 20

func openMP4(ctx context.Context, f *File, head []byte) (bool, error) {
	switch string(head[4:8]) {
	case "ftyp", "moov", "mdat", "free", "wide", "skip", "styp", "pnot", "uuid":
	default:
		return false, nil
	}
	size := f.reader.Size()
	var moov []byte
	var m *movie
	b := &buffered{ctx: ctx, r: f.reader, ahead: 4096}
	for at := int64(0); at+8 <= size; {
		header := b.view(at, 16)
		if len(header) < 8 {
			break
		}
		length := int64(binary.BigEndian.Uint32(header))
		if length == 1 && len(header) == 16 {
			length = int64(binary.BigEndian.Uint64(header[8:]))
		} else if length == 0 {
			length = size - at
		}
		if length < 8 {
			break
		}
		kind := string(header[4:8])
		if (kind == "moov" && m == nil) || (kind == "moof" && m != nil) {
			if length > limit {
				return false, fmt.Errorf("%w: its index is too large", ErrDamaged)
			}
			data := make([]byte, min(length, size-at))
			if n, err := f.reader.ReadAt(ctx, data, at); n < len(data) {
				return false, err
			}
			if kind == "moov" {
				moov = data
				var err error
				if m, err = readMovie(f, moov); err != nil {
					return false, err
				}
				// A whole file's index is complete; what follows is data.
				if !m.fragmented {
					break
				}
			} else {
				m.fragment(data, at)
			}
		}
		at += length
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if m == nil {
		return false, fmt.Errorf("%w: it has no index, as when a recording is still being written", ErrDamaged)
	}
	m.finish()
	f.format = indexed{f.reader}
	return true, nil
}

type movie struct {
	file       *File
	fragmented bool
	scale      float64
	duration   float64
	tracks     map[uint32]*mp4Track
	order      []*mp4Track
}

type mp4Track struct {
	*Track
	scale float64
	// edits are the stretches of the media that are shown.
	edits []edit
	// next is the decoding time a fragment without one goes on from.
	next int64
	// Defaults of a fragment's samples (trex).
	defaultDuration, defaultSize, defaultFlags uint32
	ticks                                      float64
	shortest                                   uint32
	count                                      int
	// bytes is the size of the file.
	bytes int64
}

// edit shows the media from media to media+length at the movie time at, all in seconds;
// length is 0 for the rest of the track.
type edit struct{ at, media, length float64 }

func readMovie(f *File, moov []byte) (*movie, error) {
	m := &movie{file: f, tracks: map[uint32]*mp4Track{}}
	root := &box{kind: "moov", start: 8, end: len(moov)}
	if binary.BigEndian.Uint32(moov) == 1 {
		root.start = 16
	}
	u32 := func(at int) uint32 { return binary.BigEndian.Uint32(moov[at:]) }
	if mvhd := child(moov, root, "mvhd"); mvhd != nil {
		if moov[mvhd.start] == 1 {
			m.scale, m.duration = float64(u32(mvhd.start+20)), float64(binary.BigEndian.Uint64(moov[mvhd.start+24:]))
		} else {
			m.scale, m.duration = float64(u32(mvhd.start+12)), float64(u32(mvhd.start+16))
			// All ones is "unknown".
			if m.duration == math.MaxUint32 {
				m.duration = 0
			}
		}
	}
	mvex := child(moov, root, "mvex")
	m.fragmented = mvex != nil
	var err error
	boxes(moov, root.start, root.end, func(b box) bool {
		if b.kind == "trak" {
			var t *mp4Track
			if t, err = m.track(moov, &b); err != nil {
				return false
			}
			if t != nil {
				m.tracks[t.number] = t
				m.order = append(m.order, t)
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if mvex != nil {
		boxes(moov, mvex.start, mvex.end, func(b box) bool {
			if b.kind == "trex" {
				if t := m.tracks[u32(b.start+4)]; t != nil {
					t.defaultDuration, t.defaultSize, t.defaultFlags = u32(b.start+12), u32(b.start+16), u32(b.start+20)
				}
			}
			return true
		})
	}
	return m, nil
}

func (m *movie) track(d []byte, trak *box) (*mp4Track, error) {
	u16 := func(at int) int { return int(binary.BigEndian.Uint16(d[at:])) }
	u32 := func(at int) uint32 { return binary.BigEndian.Uint32(d[at:]) }
	tkhd, mdia := child(d, trak, "tkhd"), child(d, trak, "mdia")
	mdhd, hdlr, stbl := child(d, mdia, "mdhd"), child(d, mdia, "hdlr"), child(d, mdia, "minf", "stbl")
	stsd := child(d, stbl, "stsd")
	if tkhd == nil || mdhd == nil || hdlr == nil || stsd == nil || u32(stsd.start+4) == 0 {
		return nil, nil
	}
	t := &mp4Track{Track: &Track{Aspect: [2]int{1, 1}}, bytes: m.file.reader.Size()}
	switch string(d[hdlr.start+8 : hdlr.start+12]) {
	case "vide":
		t.Kind = Video
	case "soun":
		t.Kind = Audio
	default:
		return nil, nil
	}
	matrix := tkhd.start + 40
	t.number = u32(tkhd.start + 12)
	if d[tkhd.start] == 1 {
		matrix, t.number = tkhd.start+52, u32(tkhd.start+20)
	}
	t.scale = float64(u32(mdhd.start + 12))
	if d[mdhd.start] == 1 {
		t.scale = float64(u32(mdhd.start + 20))
	}
	if t.scale == 0 {
		return nil, nil
	}
	entry := stsd.start + 8
	end := min(stsd.end, entry+int(u32(entry)))
	if t.Kind == Video {
		t.Width, t.Height = u16(entry+32), u16(entry+34)
		// The matrix turns the picture: [a b; c d] with a and d zero is a quarter turn.
		a, b := int32(u32(matrix)), int32(u32(matrix+4))
		switch {
		case a == 0 && b > 0:
			t.Turn = 1
		case a < 0 && b == 0 && int32(u32(matrix+16)) < 0:
			t.Turn = 2
		case a == 0 && b < 0:
			t.Turn = 3
		}
		t.visual(d, string(d[entry+4:entry+8]), &box{start: entry + 86, end: end})
	} else {
		t.sound(d, entry, end)
	}
	t.readEdits(d, child(d, trak, "edts", "elst"), m.scale)
	if t.Kind == Audio && len(t.edits) == 0 {
		t.readGaps(d)
	}
	if err := t.table(d, stbl); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *mp4Track) visual(d []byte, format string, entry *box) {
	config := func(kind string) {
		if b := child(d, entry, kind); b != nil {
			t.Config = d[b.start:b.end]
		}
	}
	if b := child(d, entry, "pasp"); b != nil {
		h, v := int(binary.BigEndian.Uint32(d[b.start:])), int(binary.BigEndian.Uint32(d[b.start+4:]))
		if h > 0 && v > 0 {
			t.Aspect = [2]int{h, v}
		}
	}
	if b := child(d, entry, "colr"); b != nil && b.end-b.start >= 10 {
		if c := d[b.start:b.end]; string(c[:4]) == "nclx" || string(c[:4]) == "nclc" {
			t.Colors = Colors{
				Primaries: int(binary.BigEndian.Uint16(c[4:])), Transfer: int(binary.BigEndian.Uint16(c[6:])),
				Matrix: int(binary.BigEndian.Uint16(c[8:])), Full: len(c) > 10 && c[10]&0x80 != 0,
			}
		}
	}
	switch format {
	case "avc1", "avc2", "avc3", "avc4":
		t.Codec = "h264"
		config("avcC")
	case "hvc1", "hev1", "dvh1", "dvhe":
		t.Codec = "hevc"
		config("hvcC")
	case "vp08":
		t.Codec = "vp8"
	case "vp09":
		t.Codec = "vp9"
		config("vpcC")
		if c := t.Config; len(c) >= 10 && t.Colors == (Colors{}) {
			t.Colors = Colors{Full: c[6]&1 != 0, Primaries: int(c[7]), Transfer: int(c[8]), Matrix: int(c[9])}
		}
	case "av01":
		t.Codec = "av1"
		config("av1C")
	case "jpeg", "mjpa", "mjpg", "AVDJ", "dmb1":
		t.Codec = "mjpeg"
	case "mp4v", "XVID", "DIVX", "xvid", "divx", "DX50":
		t.Codec = "mpeg4"
		if b := child(d, entry, "esds"); b != nil {
			t.descriptors(d[b.start+4 : b.end])
		}
	case "apch", "apcn", "apcs", "apco", "ap4h", "ap4x":
		t.Codec, t.Config = "prores", []byte(format)
	case "mpg1", "mpg2", "m2v1", "mp2v", "hdv1", "hdv2", "hdv3", "hdv5", "hdv6", "hdv7", "hdv8", "hdv9", "hdva", "hdvb", "hdvc", "hdvd", "hdve", "hdvf",
		"mx3n", "mx3p", "mx4n", "mx4p", "mx5n", "mx5p", "xdv1", "xdv2", "xdv3", "xdv4", "xdv5", "xdv6", "xdv7", "xdv8", "xdv9", "xdva", "xdvb", "xdvc", "xdvd", "xdve", "xdvf",
		"xd54", "xd55", "xd59", "xd5a", "xd5b", "xd5c", "xd5d", "xd5e", "xd5f", "xdhd", "xdh2":
		t.Codec = "mpeg2video"
	case "s263", "h263", "H263":
		t.Codec = "h263"
	case "2vuy", "2Vuy", "yuvs", "yuv2", "raw ", "BGRA":
		t.Codec = "raw"
		bits := int(binary.BigEndian.Uint16(d[entry.start-4:]))
		t.Config = rawConfig(format, t.Width, t.Height, bits, false, nil)
	case "png ":
		t.Codec = "png"
	default:
		t.Codec = format
	}
}

func (t *mp4Track) sound(d []byte, entry, end int) {
	u16 := func(at int) int { return int(binary.BigEndian.Uint16(d[at:])) }
	u32 := func(at int) int { return int(binary.BigEndian.Uint32(d[at:])) }
	format := string(d[entry+4 : entry+8])
	t.Channels, t.Rate = u16(entry+24), u32(entry+32)>>16
	bits := u16(entry + 26)
	children := entry + 36
	// QuickTime's later versions put more fields before the boxes.
	switch u16(entry + 16) {
	case 1:
		children += 16
	case 2:
		t.Rate = int(math.Float64frombits(binary.BigEndian.Uint64(d[entry+40:])))
		t.Channels, bits = u32(entry+48), u32(entry+56)
		flags := u32(entry + 60)
		if format == "lpcm" {
			t.PCM = PCM{Bits: bits, Float: flags&1 != 0, Big: flags&2 != 0}
		}
		children = entry + 72
	}
	inside := &box{start: children, end: end}
	if wave := child(d, inside, "wave"); wave != nil && child(d, inside, "esds") == nil {
		inside = wave
	}
	switch format {
	case "mp4a":
		t.Codec = "aac"
		if b := child(d, inside, "esds"); b != nil {
			t.descriptors(d[b.start+4 : b.end])
		}
	case "Opus":
		t.Codec = "opus"
		if b := child(d, inside, "dOps"); b != nil {
			t.Config = opusHead(d[b.start:b.end])
		}
		t.Rate = 48000
	case "fLaC":
		t.Codec = "flac"
		if b := child(d, inside, "dfLa"); b != nil {
			// A FLAC STREAMINFO block behind the box's version and the block's own header.
			t.Config = d[b.start+8 : b.end]
		}
	case ".mp3", "ms\x00\x55":
		t.Codec = "mp3"
	case "alac":
		t.Codec = "alac"
		if b := child(d, inside, "alac"); b != nil {
			t.Config = d[b.start+4 : b.end]
		}
	case ".mp1", ".mp2":
		t.Codec = "mp3"
	case "ac-3", "ec-3":
		t.Codec = format
	case "sowt", "twos", "in24", "in32", "fl32", "fl64", "raw ", "lpcm", "alaw", "ulaw", "ipcm", "fpcm":
		t.Codec = "pcm"
		little := false
		if b := child(d, inside, "enda"); b != nil {
			little = u16(b.start) == 1
		}
		if b := child(d, inside, "pcmC"); b != nil {
			little, bits = d[b.start+4]&1 != 0, int(d[b.start+5])
		}
		switch format {
		case "sowt":
			t.PCM = PCM{Bits: bits}
		case "twos":
			t.PCM = PCM{Bits: bits, Big: true}
		case "in24":
			t.PCM = PCM{Bits: 24, Big: !little}
		case "in32":
			t.PCM = PCM{Bits: 32, Big: !little}
		case "fl32":
			t.PCM = PCM{Bits: 32, Float: true, Big: !little}
		case "fl64":
			t.PCM = PCM{Bits: 64, Float: true, Big: !little}
		case "raw ":
			t.PCM = PCM{Bits: 8, Unsigned: true}
		case "alaw":
			t.PCM = PCM{Bits: 8, Law: 'a'}
		case "ulaw":
			t.PCM = PCM{Bits: 8, Law: 'u'}
		case "ipcm":
			t.PCM = PCM{Bits: bits, Big: !little}
		case "fpcm":
			t.PCM = PCM{Bits: bits, Big: !little, Float: true}
		}
	default:
		t.Codec = format
	}
}

// opusHead turns an MP4's Opus box, whose numbers are big-endian, into the header Ogg and
// WebM carry, without its name.
func opusHead(b []byte) []byte {
	out := append([]byte(nil), b...)
	if len(out) >= 11 {
		out[0] = 1
		out[2], out[3] = b[3], b[2]
		out[4], out[5], out[6], out[7] = b[7], b[6], b[5], b[4]
		out[8], out[9] = b[9], b[8]
	}
	return out
}

// descriptors finds the audio's kind and its decoder's configuration in an esds box
// (ISO/IEC 14496-1): nested tag, length, body.
func (t *mp4Track) descriptors(d []byte) {
	for at := 0; at+2 <= len(d); {
		tag := d[at]
		at++
		length := 0
		for range 4 {
			b := d[at]
			at++
			length = length<<7 | int(b&127)
			if b&128 == 0 {
				break
			}
		}
		switch tag {
		case 3: // ES descriptor: an id, then optional fields its flags name.
			flags := d[at+2]
			at += 3
			if flags&0x80 != 0 {
				at += 2
			}
			if flags&0x40 != 0 {
				at += 1 + int(d[at])
			}
			if flags&0x20 != 0 {
				at += 2
			}
		case 4: // Decoder configuration: the object type, 12 other bytes, then tag 5.
			switch d[at] {
			case 0x60, 0x61, 0x62, 0x63, 0x64, 0x65, 0x6a:
				t.Codec = "mpeg2video"
			case 0x6c:
				t.Codec = "mjpeg"
			case 0x6d:
				t.Codec = "png"
			case 0x69, 0x6b:
				t.Codec = "mp3"
			case 0xa5:
				t.Codec = "ac-3"
			case 0xa6:
				t.Codec = "ec-3"
			}
			at += 13
		case 5:
			t.Config = d[at:min(len(d), at+length)]
			return
		default:
			at += length
		}
	}
}

func (t *mp4Track) readEdits(d []byte, elst *box, movieScale float64) {
	if elst == nil || movieScale == 0 {
		return
	}
	at, position := elst.start+8, 0.0
	for range int(binary.BigEndian.Uint32(d[elst.start+4:])) {
		var length, media float64
		if d[elst.start] == 1 {
			length, media = float64(binary.BigEndian.Uint64(d[at:])), float64(int64(binary.BigEndian.Uint64(d[at+8:])))
			at += 20
		} else {
			length, media = float64(binary.BigEndian.Uint32(d[at:])), float64(int32(binary.BigEndian.Uint32(d[at+4:])))
			at += 12
		}
		length /= movieScale
		// An empty edit, with a media time of -1, is a delay.
		if media >= 0 {
			t.edits = append(t.edits, edit{at: position, media: media / t.scale, length: length})
		}
		position += length
	}
	// Encoders write the length of a single edit loosely, and fragmented files as zero: it
	// only says where the track starts.
	if len(t.edits) == 1 {
		e := &t.edits[0]
		if e.length == 0 {
			e.length = math.Inf(1)
		}
	}
}

// readGaps reads how much silence the encoder put around the sound, which Apple's tools
// write as text, in hexadecimal, instead of an edit.
func (t *mp4Track) readGaps(d []byte) {
	_, after, found := bytes.Cut(d, []byte("iTunSMPB"))
	if _, after, _ = bytes.Cut(after, []byte("data")); !found || len(after) < 8 {
		return
	}
	var zero, before, end, length int64
	if n, _ := fmt.Sscanf(string(after[8:min(len(after), 60)]), "%x %x %x %x", &zero, &before, &end, &length); n == 4 && before > 0 && length > 0 {
		t.edits = []edit{{media: float64(before) / t.scale, length: float64(length) / t.scale}}
	}
}

// shown is when a sample at media seconds is shown, and whether it is.
func (t *mp4Track) shown(media float64) (float64, bool) {
	if len(t.edits) == 0 {
		return media, true
	}
	// Hidden samples keep a time in order with the shown ones, so that looking for the
	// keyframe before a time finds one that was cut.
	first := t.edits[0]
	if media < first.media-slack {
		return first.at + media - first.media, false
	}
	for i, e := range t.edits {
		if i+1 < len(t.edits) && media >= t.edits[i+1].media-slack && t.edits[i+1].media > e.media {
			continue
		}
		at := e.at + media - e.media
		if media < e.media+e.length+slack {
			return at, true
		}
		if i+1 < len(t.edits) {
			at = t.edits[i+1].at
		}
		return at, false
	}
	return 0, false
}

// slack is for files whose movie clock, which edits are written in, is coarser than the
// track's.
const slack = 0.0005

// table reads a whole file's samples from the five tables that describe them.
func (t *mp4Track) table(d []byte, stbl *box) error {
	u32 := func(at int) uint32 { return binary.BigEndian.Uint32(d[at:]) }
	stsz, stts, stsc := child(d, stbl, "stsz"), child(d, stbl, "stts"), child(d, stbl, "stsc")
	chunks, wide := child(d, stbl, "stco"), false
	if chunks == nil {
		chunks, wide = child(d, stbl, "co64"), true
	}
	if stsz == nil || stts == nil || stsc == nil || chunks == nil {
		return nil
	}
	fixed, count := u32(stsz.start+4), int(u32(stsz.start+8))
	if count == 0 {
		return nil
	}
	// Every sample has a byte at least, so a larger count is damage, not a reason to make room.
	if (fixed == 0 && count > (stsz.end-stsz.start-12)/4) || int64(count) > t.bytes {
		return fmt.Errorf("%w: a sample table is cut short", ErrDamaged)
	}
	chunkOffset := func(c int) int64 {
		if wide {
			return int64(binary.BigEndian.Uint64(d[chunks.start+8+8*c:]))
		}
		return int64(u32(chunks.start + 8 + 4*c))
	}
	// perChunk calls each with a chunk's offset, first sample and number of samples.
	perChunk := func(each func(offset int64, first, n int)) {
		total := int(u32(chunks.start + 4))
		for e, s, n := 0, 0, int(u32(stsc.start+4)); e < n; e++ {
			from, per := int(u32(stsc.start+8+12*e))-1, int(u32(stsc.start+12+12*e))
			to := total
			if e+1 < n {
				to = min(total, int(u32(stsc.start+8+12*(e+1)))-1)
			}
			for c := from; c < to && s < count; c++ {
				k := min(per, count-s)
				each(chunkOffset(c), s, k)
				s += k
			}
		}
	}
	if t.Codec == "pcm" {
		// Each moment of uncompressed audio is a sample of its own, 48,000 a second: the
		// chunks they are stored in take their place.
		frame := t.PCM.Bits / 8 * t.Channels
		if frame == 0 || t.Rate == 0 {
			return nil
		}
		step := 1.0
		if u32(stts.start+4) > 0 {
			step = float64(u32(stts.start + 12))
		}
		perChunk(func(offset int64, first, n int) {
			at, _ := t.shown(float64(first) * step / t.scale)
			t.samples = append(t.samples, Sample{At: at, Offset: offset, Size: int32(n * frame), Key: true})
		})
		t.ticks = float64(count) * step
		return nil
	}
	t.samples = make([]Sample, count)
	i, ticks := 0, 0.0
	times := make([]float64, count)
	entries := int(u32(stts.start + 4))
	for e := range entries {
		n, delta := int(u32(stts.start+8+8*e)), u32(stts.start+12+8*e)
		// The last frame's length is whatever the writer put there.
		if delta > 0 && (t.shortest == 0 || delta < t.shortest) && !(e == entries-1 && n == 1 && entries > 1) {
			t.shortest = delta
		}
		for ; n > 0 && i < count; n-- {
			times[i] = ticks
			ticks += float64(delta)
			i++
		}
	}
	for ; i < count; i++ {
		times[i] = ticks
	}
	t.ticks, t.count = ticks, count
	if ctts := child(d, stbl, "ctts"); ctts != nil {
		i = 0
		for e := range int(u32(ctts.start + 4)) {
			// Version 0 is unsigned on paper; writers put negative offsets in it all the same.
			offset := float64(int32(u32(ctts.start + 12 + 8*e)))
			for n := int(u32(ctts.start + 8 + 8*e)); n > 0 && i < count; n-- {
				times[i] += offset
				i++
			}
		}
	}
	perChunk(func(offset int64, first, n int) {
		for s := first; s < first+n; s++ {
			size := fixed
			if fixed == 0 {
				size = u32(stsz.start + 12 + 4*s)
			}
			t.samples[s].Offset, t.samples[s].Size = offset, int32(size)
			offset += int64(size)
		}
	})
	for s := range t.samples {
		at, ok := t.shown(times[s] / t.scale)
		t.samples[s].At, t.samples[s].Hidden = at, !ok
	}
	if stss := child(d, stbl, "stss"); stss != nil && t.Kind == Video {
		for e := range int(u32(stss.start + 4)) {
			if k := int(u32(stss.start+8+4*e)) - 1; k >= 0 && k < count {
				t.samples[k].Key = true
			}
		}
	} else {
		for s := range t.samples {
			t.samples[s].Key = true
		}
	}
	return nil
}

// fragment adds the samples of a moof box, which begins at offset in the file.
func (m *movie) fragment(d []byte, offset int64) {
	defer func() { _ = recover() }() // A file still being written ends in half a fragment.
	u32 := func(at int) uint32 { return binary.BigEndian.Uint32(d[at:]) }
	boxes(d, 8, len(d), func(traf box) bool {
		tfhd := child(d, &traf, "tfhd")
		if traf.kind != "traf" || tfhd == nil {
			return true
		}
		t := m.tracks[u32(tfhd.start+4)]
		if t == nil {
			return true
		}
		flags, at := u32(tfhd.start)&0xffffff, tfhd.start+8
		base := offset
		duration, size, sampleFlags := t.defaultDuration, t.defaultSize, t.defaultFlags
		if flags&1 != 0 {
			base = int64(binary.BigEndian.Uint64(d[at:]))
			at += 8
		}
		if flags&2 != 0 {
			at += 4
		}
		if flags&8 != 0 {
			duration = u32(at)
			at += 4
		}
		if flags&0x10 != 0 {
			size = u32(at)
			at += 4
		}
		if flags&0x20 != 0 {
			sampleFlags = u32(at)
		}
		if tfdt := child(d, &traf, "tfdt"); tfdt != nil {
			t.next = int64(u32(tfdt.start + 4))
			if d[tfdt.start] == 1 {
				t.next = int64(binary.BigEndian.Uint64(d[tfdt.start+4:]))
			}
		}
		position := base
		boxes(d, traf.start, traf.end, func(trun box) bool {
			if trun.kind != "trun" {
				return true
			}
			flags, at := u32(trun.start)&0xffffff, trun.start+8
			if flags&1 != 0 {
				position = base + int64(int32(u32(at)))
				at += 4
			}
			first := sampleFlags
			if flags&4 != 0 {
				first = u32(at)
				at += 4
			}
			for i := range min(int(u32(trun.start+4)), int(t.bytes)-len(t.samples)) {
				duration, size, sampleFlags, shift := duration, size, sampleFlags, int32(0)
				if flags&0x100 != 0 {
					duration = u32(at)
					at += 4
				}
				if flags&0x200 != 0 {
					size = u32(at)
					at += 4
				}
				if flags&0x400 != 0 {
					sampleFlags = u32(at)
					at += 4
				} else if i == 0 {
					sampleFlags = first
				}
				if flags&0x800 != 0 {
					shift = int32(u32(at))
					at += 4
				}
				shownAt, ok := t.shown(float64(t.next+int64(shift)) / t.scale)
				// The "non-sync" bit says that a sample needs others.
				t.samples = append(t.samples, Sample{At: shownAt, Offset: position, Size: int32(size),
					Key: t.Kind == Audio || sampleFlags&0x10000 == 0, Hidden: !ok})
				if duration > 0 && (t.shortest == 0 || duration < t.shortest) {
					t.shortest = duration
				}
				position += int64(size)
				t.next += int64(duration)
				t.ticks += float64(duration)
				t.count++
			}
			return true
		})
		return true
	})
}

func (m *movie) finish() {
	f := m.file
	for _, t := range m.order {
		if len(t.samples) == 0 {
			continue
		}
		t.index()
		if t.Kind == Audio && len(t.edits) > 0 && t.samples[0].Hidden {
			// The cut can be inside a packet, whose end is then the first that is heard.
			t.Start = min(t.Start, t.edits[0].at)
		}
		last := 0.0
		if t.count > 0 {
			last = t.ticks / float64(t.count) / t.scale
		} else if n := len(t.samples); t.Rate > 0 && t.PCM.Bits > 0 {
			last = float64(int(t.samples[n-1].Size)/(t.PCM.Bits/8*t.Channels)) / float64(t.Rate)
		}
		t.End += last
		if t.Kind == Video && t.ticks > 0 {
			t.FPS = float64(t.count) / (t.ticks / t.scale)
			if t.shortest > 0 {
				t.Peak = t.scale / float64(t.shortest)
			}
		}
		f.Tracks = append(f.Tracks, t.Track)
	}
	// A photograph beside audio is cover art.
	if len(f.Tracks) > 1 {
		kept := f.Tracks[:0]
		for _, t := range f.Tracks {
			if t.Kind == Audio || len(t.samples) > 1 || t.Codec != "mjpeg" && t.Codec != "png" {
				kept = append(kept, t)
			}
		}
		f.Tracks = kept
	}
	f.align()
	if m.scale > 0 {
		f.Duration = m.duration / m.scale
	}
	if f.Duration == 0 {
		for _, t := range f.Tracks {
			f.Duration = max(f.Duration, t.End)
		}
	}
}
