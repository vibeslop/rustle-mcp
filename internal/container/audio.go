package container

import (
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/ac3"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/vorbis"

	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

// Audio files: WAV and AIFF, FLAC, Ogg, and the bare streams of AAC (ADTS), Dolby Digital
// and MP3.

// pieces describes bytes [from, to) that play at a steady rate, a second to a sample.
func (t *Track) pieces(from, to int64, bytesPerSecond float64, unit int64) {
	step := max(unit, int64(bytesPerSecond)/unit*unit)
	for at := from; at < to; at += step {
		t.samples = append(t.samples, Sample{At: float64(at-from) / bytesPerSecond, Offset: at, Size: int32(min(step, to-at)), Key: true})
	}
	t.index()
	t.End = float64(to-from) / bytesPerSecond
}

func (f *File) sound(t *Track) {
	f.Tracks, f.Duration, f.format = []*Track{t}, t.End, indexed{f.reader}
}

func openWAV(ctx context.Context, f *File, head []byte) (bool, error) {
	kind := string(head[8:12])
	aiff := string(head[:4]) == "FORM" && (kind == "AIFF" || kind == "AIFC")
	wave := (string(head[:4]) == "RIFF" || string(head[:4]) == "RF64") && kind == "WAVE"
	if !aiff && !wave {
		return false, nil
	}
	order := binary.ByteOrder(binary.LittleEndian)
	if aiff {
		order = binary.BigEndian
	}
	t := &Track{Kind: Audio, Codec: "pcm"}
	size, align := f.reader.Size(), 0
	b := &buffered{ctx: ctx, r: f.reader, ahead: 4096}
	var from, to int64
	for at := int64(12); at+8 <= size; {
		header := b.view(at, 8)
		if len(header) < 8 {
			break
		}
		id, length := string(header[:4]), int64(order.Uint32(header[4:]))
		body := at + 8
		switch id {
		case "fmt ":
			d := b.view(body, int(min(length, 64)))
			a, speed, err := t.wave(d, order)
			if err != nil {
				return false, err
			}
			if align = a; t.Codec != "pcm" {
				align = max(1, speed)
			}
		case "COMM":
			d := b.view(body, int(min(length, 32)))
			if len(d) < 18 {
				return false, ErrDamaged
			}
			t.Channels = int(order.Uint16(d))
			t.PCM = PCM{Bits: (int(order.Uint16(d[6:])) + 7) / 8 * 8, Big: true}
			// The rate is an 80-bit float.
			exponent := int(order.Uint16(d[8:])&0x7fff) - 16383 - 63
			t.Rate = int(math.Ldexp(float64(order.Uint64(d[10:])), exponent))
			if len(d) >= 22 {
				switch string(d[18:22]) {
				case "NONE", "twos":
				case "sowt":
					t.PCM.Big = false
				case "fl32", "FL32":
					t.PCM.Float = true
				case "alaw":
					t.PCM = PCM{Bits: 8, Law: 'a'}
				case "ulaw":
					t.PCM = PCM{Bits: 8, Law: 'u'}
				default:
					t.Codec = string(d[18:22])
				}
			}
			align = t.Channels * t.PCM.Bits / 8
		case "data", "SSND":
			from = body
			if id == "SSND" {
				from += 8
			}
			to = body + length
			// A writer that streams leaves the size at 0 or all ones: the samples run to the end.
			if length == 0 || length >= 0xfffffffe || to > size {
				to = size
			}
		}
		if from > 0 && align > 0 {
			break
		}
		at = body + length + length&1
	}
	if from == 0 || align == 0 || t.Rate <= 0 || t.Channels <= 0 {
		return false, fmt.Errorf("%w: a WAV without sound", ErrDamaged)
	}
	if t.Codec == "pcm" {
		if t.PCM.Bits < 8 || align != t.Channels*(t.PCM.Bits/8) {
			return false, fmt.Errorf("%w: a WAV whose header contradicts itself", ErrDamaged)
		}
		t.pieces(from, to-(to-from)%int64(align), float64(align)*float64(t.Rate), int64(align))
	} else {
		// align holds the bytes a second.
		t.pieces(from, to, float64(align), 1)
	}
	f.sound(t)
	return true, nil
}

// tagged is where the sound starts behind any ID3 tags.
func tagged(b *buffered) int64 {
	at := int64(0)
	for {
		h := b.view(at, 10)
		if len(h) < 10 || string(h[:3]) != "ID3" {
			return at
		}
		size := int64(h[6]&127)<<21 | int64(h[7]&127)<<14 | int64(h[8]&127)<<7 | int64(h[9]&127)
		at += 10 + size
		if h[5]&0x10 != 0 {
			at += 10
		}
	}
}

func openFLAC(ctx context.Context, f *File, head []byte) (bool, error) {
	b := &buffered{ctx: ctx, r: f.reader, ahead: 64 << 10}
	at := tagged(b)
	if string(b.view(at, 4)) != "fLaC" {
		return false, nil
	}
	t := &Track{Kind: Audio, Codec: "flac"}
	at += 4
	for {
		h := b.view(at, 4)
		if len(h) < 4 {
			return false, ErrDamaged
		}
		last, kind, size := h[0]&0x80 != 0, h[0]&0x7f, int64(h[1])<<16|int64(h[2])<<8|int64(h[3])
		if kind == 0 {
			t.Config = bytes.Clone(b.view(at+4, int(size)))
		}
		at += 4 + size
		if last {
			break
		}
	}
	if len(t.Config) < 34 {
		return false, ErrDamaged
	}
	c := t.Config
	t.Rate = int(c[10])<<12 | int(c[11])<<4 | int(c[12])>>4
	t.Channels = int(c[12]>>1&7) + 1
	total := int64(c[13]&15)<<32 | int64(binary.BigEndian.Uint32(c[14:]))
	fixed := int64(binary.BigEndian.Uint16(c))
	if t.Rate == 0 {
		return false, ErrDamaged
	}
	// A frame doesn't say how long it is, only where it belongs. Its header is found by its
	// sync code and checksum, and is taken when it continues the count.
	size := f.reader.Size()
	b.ahead = 1 << 20
	next := int64(0)
	for at < size {
		data := b.view(at, int(min(size-at, 1<<20)))
		if len(data) == 0 {
			break
		}
		i := 0
		for i < len(data) {
			k := bytes.IndexByte(data[i:], 0xff)
			if k < 0 {
				i = len(data)
				break
			}
			i += k
			if len(data)-i < 16 && at+int64(len(data)) < size {
				break // The header may go on in the next block.
			}
			if first, n, ok := flacHeader(data[i:], fixed); ok && (first == next || len(t.samples) == 0) {
				t.samples = append(t.samples, Sample{At: float64(first) / float64(t.Rate), Offset: at + int64(i), Key: true})
				next = first + n
			}
			i++
		}
		if i == 0 {
			break
		}
		at += int64(i)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for i := range t.samples {
		end := size
		if i+1 < len(t.samples) {
			end = t.samples[i+1].Offset
		}
		t.samples[i].Size = int32(min(end-t.samples[i].Offset, 16<<20))
	}
	if len(t.samples) == 0 {
		return false, ErrDamaged
	}
	t.index()
	if total == 0 {
		total = next
	}
	t.End = float64(total) / float64(t.Rate)
	f.sound(t)
	return true, nil
}

// flacHeader is a frame's first sample and how many it has.
func flacHeader(d []byte, fixed int64) (first, count int64, ok bool) {
	if len(d) < 6 || d[0] != 0xff || d[1]&0xfe != 0xf8 || d[2]>>4 == 0 || d[2]&15 == 15 || d[3]>>4 > 10 || d[3]&1 != 0 {
		return 0, 0, false
	}
	// The count is written like UTF-8.
	at := 4
	number := int64(d[at])
	extra := 0
	for mask := byte(0x80); d[at]&mask != 0; mask >>= 1 {
		extra++
	}
	switch {
	case extra == 1 || extra > 7:
		return 0, 0, false
	case extra > 1:
		number = int64(d[at]) & (1<<(7-extra) - 1)
		if len(d) < at+extra+4 {
			return 0, 0, false
		}
		for _, x := range d[at+1 : at+extra] {
			if x&0xc0 != 0x80 {
				return 0, 0, false
			}
			number = number<<6 | int64(x&0x3f)
		}
		at += extra
	default:
		at++
	}
	if len(d) < at+4 {
		return 0, 0, false
	}
	switch s := d[2] >> 4; {
	case s == 1:
		count = 192
	case s <= 5:
		count = 576 << (s - 2)
	case s == 6:
		count = int64(d[at]) + 1
		at++
	case s == 7:
		count = int64(d[at])<<8 | int64(d[at+1]) + 1
		at += 2
	default:
		count = 256 << (s - 8)
	}
	switch d[2] & 15 {
	case 12:
		at++
	case 13, 14:
		at += 2
	}
	if at >= len(d) {
		return 0, 0, false
	}
	crc := byte(0)
	for _, x := range d[:at] {
		crc ^= x
		for range 8 {
			crc = crc<<1 ^ crc>>7*7
		}
	}
	if crc != d[at] {
		return 0, 0, false
	}
	if d[1]&1 == 0 {
		number *= fixed
	}
	return number, count, true
}

func openOgg(ctx context.Context, f *File, head []byte) (bool, error) {
	if string(head[:4]) != "OggS" {
		return false, nil
	}
	size := f.reader.Size()
	if size > limit {
		return false, fmt.Errorf("%w: an Ogg file this large", ErrUnknown)
	}
	data := make([]byte, size)
	if n, err := f.reader.ReadAt(ctx, data, 0); n < len(data) {
		return false, err
	}
	// Packets are cut into pages of 64 kB at most. They are put together here, so that each
	// is one stretch of bytes.
	whole := make(Memory, 0, len(data))
	t := &Track{Kind: Audio}
	serial := uint32(0)
	type packet struct {
		from, to int
		granule  int64 // of the page it ends on
	}
	var packets []packet
	open := 0
	for at := 0; at+27 <= len(data); {
		if string(data[at:at+4]) != "OggS" {
			k := bytes.Index(data[at:], []byte("OggS"))
			if k < 0 {
				break
			}
			at += k
			continue
		}
		h := data[at:]
		segments := int(h[26])
		if len(h) < 27+segments {
			break
		}
		granule, number := int64(binary.LittleEndian.Uint64(h[6:])), binary.LittleEndian.Uint32(h[14:])
		body := at + 27 + segments
		length := 0
		for _, s := range h[27 : 27+segments] {
			length += int(s)
		}
		if t.Codec == "" && h[5]&2 != 0 && body+length <= len(data) {
			switch d := data[body : body+length]; {
			case bytes.HasPrefix(d, []byte("OpusHead")):
				t.Codec, t.Config, t.Rate, t.Channels = "opus", bytes.Clone(d[8:]), 48000, int(d[9])
				serial = number
			case bytes.HasPrefix(d, []byte("\x01vorbis")) && len(d) >= 30:
				t.Codec, t.Rate, t.Channels = "vorbis", int(binary.LittleEndian.Uint32(d[12:])), int(d[11])
				serial = number
			case bytes.HasPrefix(d, []byte("\x7fFLAC")) && len(d) >= 51:
				t.Codec, t.Config = "flac", bytes.Clone(d[17:])
				t.Rate, t.Channels = int(d[27])<<12|int(d[28])<<4|int(d[29])>>4, int(d[29]>>1&7)+1
				serial = number
			}
		}
		if t.Codec != "" && number == serial {
			if h[5]&1 == 0 {
				open = len(whole)
			}
			from := body
			for _, s := range h[27 : 27+segments] {
				if from+int(s) > len(data) {
					break // The file ends inside this packet: a download that stopped.
				}
				whole = append(whole, data[from:from+int(s)]...)
				from += int(s)
				// An empty packet says nothing.
				if s < 255 && len(whole) > open {
					packets = append(packets, packet{open, len(whole), granule})
					open = len(whole)
				}
			}
		}
		at = body + length
	}
	if t.Codec == "" || t.Rate == 0 {
		return false, fmt.Errorf("%w: an Ogg file without Opus, Vorbis or FLAC sound", ErrUnknown)
	}
	headers := map[string]int{"opus": 2, "vorbis": 3, "flac": 1}[t.Codec]
	if t.Codec == "vorbis" && len(packets) >= 3 {
		// The three headers as Matroska keeps them: a count, two lengths, then the headers.
		a, b := packets[0].to-packets[0].from, packets[1].to-packets[1].from
		config := []byte{2}
		for _, n := range []int{a, b} {
			for ; n >= 255; n -= 255 {
				config = append(config, 255)
			}
			config = append(config, byte(n))
		}
		for _, p := range packets[:3] {
			config = append(config, whole[p.from:p.to]...)
		}
		t.Config = config
	}
	skip := int64(0)
	length := opusLength
	switch t.Codec {
	case "opus":
		if len(t.Config) >= 4 {
			skip = int64(binary.LittleEndian.Uint16(t.Config[2:]))
		}
	case "vorbis":
		var err error
		if length, err = vorbis.Lengths(t.Config); err != nil {
			return false, fmt.Errorf("%w: %w", ErrDamaged, err)
		}
	}
	// A page says when its last packet ends. The first page can hold more than it says, which
	// is sound before the start to leave out, or say more, in a piece of a longer stream.
	at, base := int64(0), int64(0)
	if packets = packets[min(headers, len(packets)):]; t.Codec != "flac" && len(packets) > 0 {
		sum, last := int64(0), 0
		lengths := make([]int64, len(packets))
		for i, p := range packets {
			lengths[i] = length(whole[p.from:p.to])
			if p.granule == packets[0].granule {
				sum, last = sum+lengths[i], i
			}
		}
		length = nil
		if d := packets[0].granule - sum; d > 0 {
			base = d
		} else if last+1 < len(packets) {
			at = d
		}
		for i, p := range packets {
			t.samples = append(t.samples, Sample{At: float64(at-skip) / float64(t.Rate), Offset: int64(p.from), Size: int32(p.to - p.from), Key: true})
			at += lengths[i]
			if i+1 < len(packets) && packets[i+1].granule != p.granule && t.Codec == "vorbis" {
				at = p.granule - base
			}
		}
	}
	for _, p := range packets {
		d := whole[p.from:p.to]
		if t.Codec != "flac" || len(d) == 0 || d[0] != 0xff {
			continue
		}
		first, _, ok := flacHeader(d, int64(binary.BigEndian.Uint16(t.Config[4+4:])))
		if !ok {
			continue
		}
		t.samples = append(t.samples, Sample{At: float64(first) / float64(t.Rate), Offset: int64(p.from), Size: int32(p.to - p.from), Key: true})
	}
	if len(t.samples) == 0 {
		return false, ErrDamaged
	}
	t.index()
	if last := packets[len(packets)-1].granule - base - skip; last > 0 {
		t.End = float64(last) / float64(t.Rate)
	}
	// Opus's first samples, for the decoder to settle, come before zero.
	t.Start = 0
	f.reader = whole
	f.sound(t)
	return true, nil
}

// opusLength is how many samples at 48 kHz a packet holds (RFC 6716, section 3.1).
func opusLength(p []byte) int64 {
	config := p[0] >> 3
	var frame int64
	switch {
	case config < 12:
		frame = [4]int64{480, 960, 1920, 2880}[config&3]
	case config < 16:
		frame = [2]int64{480, 960}[config&1]
	default:
		frame = 120 << (config & 3)
	}
	switch p[0] & 3 {
	case 0:
		return frame
	case 1, 2:
		return 2 * frame
	}
	if len(p) < 2 {
		return 0
	}
	return frame * int64(p[1]&63)
}

func openADTS(ctx context.Context, f *File, head []byte) (bool, error) {
	b := &buffered{ctx: ctx, r: f.reader, ahead: 1 << 20}
	at := tagged(b)
	size := func(at int64) (int64, []byte) {
		h := b.view(at, 7)
		if len(h) < 7 || h[0] != 0xff || h[1]&0xf6 != 0xf0 {
			return 0, nil
		}
		return int64(h[3]&3)<<11 | int64(h[4])<<3 | int64(h[5])>>5, h
	}
	n, h := size(at)
	if n < 8 {
		return false, nil
	}
	if second, _ := size(at + n); second == 0 && at+n < f.reader.Size() {
		return false, nil
	}
	rate := int(h[2] >> 2 & 15)
	if rate >= len(aacRates) {
		return false, ErrDamaged
	}
	t := &Track{Kind: Audio, Codec: "aac", Stream: true, Rate: aacRates[rate], Channels: int(h[2]&1<<2 | h[3]>>6)}
	t.frames(at, func(at int64) (int64, int) { n, _ := size(at); return n, 1024 })
	f.sound(t)
	return true, ctx.Err()
}

// DolbyFrame is MPEGFrame for Dolby Digital and Dolby Digital Plus. The frames that add
// speakers to the one before have no samples of their own.
func DolbyFrame(d []byte) (size, samples, rate, channels int) {
	h, ok := ac3.Parse(d)
	if !ok {
		return 0, 0, 0, 0
	}
	if h.Extra {
		return h.Size, 0, h.Rate, h.Channels
	}
	return h.Size, h.Samples(), h.Rate, h.Channels
}

func openDolby(ctx context.Context, f *File, head []byte) (bool, error) {
	b := &buffered{ctx: ctx, r: f.reader, ahead: 1 << 20}
	size, _, rate, channels := DolbyFrame(b.view(0, 8))
	if size == 0 {
		return false, nil
	}
	if next, _, _, _ := DolbyFrame(b.view(int64(size), 8)); next == 0 && int64(size) < f.reader.Size() {
		return false, nil
	}
	t := &Track{Kind: Audio, Codec: "ac-3", Stream: true, Rate: rate, Channels: channels}
	if b.view(0, 8)[5]>>3 > 10 {
		t.Codec = "ec-3"
	}
	t.frames(0, func(at int64) (int64, int) {
		n, samples, _, _ := DolbyFrame(b.view(at, 8))
		return int64(n), samples
	})
	f.sound(t)
	return true, ctx.Err()
}

// frames makes samples of about a second each from frames that say how long they are.
func (t *Track) frames(at int64, next func(at int64) (size int64, samples int)) {
	total, held := 0, 0
	for {
		size, n := next(at)
		if size == 0 {
			break
		}
		if last := len(t.samples) - 1; last >= 0 && held < t.Rate {
			t.samples[last].Size += int32(size)
		} else {
			t.samples = append(t.samples, Sample{At: float64(total) / float64(t.Rate), Offset: at, Size: int32(size), Key: true})
			held = 0
		}
		held += n
		total += n
		at += size
	}
	t.index()
	t.End = float64(total) / float64(t.Rate)
}

// MPEGFrame reads the header of an MPEG audio frame: its bytes, samples, rate and channels.
// size is 0 when there is none.
func MPEGFrame(h []byte) (size, samples, rate, channels int) {
	if len(h) < 4 || h[0] != 0xff || h[1]&0xe0 != 0xe0 {
		return 0, 0, 0, 0
	}
	version, layer := h[1]>>3&3, 4-int(h[1]>>1&3)
	bits, freq := int(h[2]>>4), int(h[2]>>2&3)
	if version == 1 || layer == 4 || bits == 0 || bits == 15 || freq == 3 {
		return 0, 0, 0, 0
	}
	rate = [3]int{44100, 48000, 32000}[freq]
	low := version != 3
	switch version {
	case 2:
		rate /= 2
	case 0:
		rate /= 4
	}
	kbps := [5][15]int{
		{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448},
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384},
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320},
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256},
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},
	}
	row := layer - 1
	if low {
		row = min(4, 2+layer)
	}
	rateBits := kbps[row][bits] * 1000
	padding := int(h[2] >> 1 & 1)
	channels = 2
	if h[3]>>6 == 3 {
		channels = 1
	}
	switch {
	case layer == 1:
		return (12*rateBits/rate + padding) * 4, 384, rate, channels
	case layer == 3 && low:
		return 72*rateBits/rate + padding, 576, rate, channels
	}
	return 144*rateBits/rate + padding, 1152, rate, channels
}

func openMP3(ctx context.Context, f *File, head []byte) (bool, error) {
	b := &buffered{ctx: ctx, r: f.reader, ahead: 256 << 10}
	at := tagged(b)
	// The first frame may follow padding; three in a row are no coincidence.
	found := false
	start := b.view(at, 64<<10)
	for i := 0; i+4 < len(start) && !found; i++ {
		k := i
		for n := 0; ; n++ {
			if n == 3 {
				found, at = true, at+int64(i)
				break
			}
			if k+4 > len(start) {
				found = n > 0 && at+int64(k) >= f.reader.Size()
				if found {
					at += int64(i)
				}
				break
			}
			size, _, _, _ := MPEGFrame(start[k:])
			if size == 0 {
				break
			}
			k += size
		}
	}
	if !found {
		return false, nil
	}
	first := bytes.Clone(b.view(at, 2048))
	size, samples, rate, channels := MPEGFrame(first)
	t := &Track{Kind: Audio, Codec: "mp3", Stream: true, Rate: rate, Channels: channels}
	// The first frame of most files is no sound but a table of contents.
	var contents []byte
	total := int64(0)
	before, after := int64(0), int64(0)
	for _, tag := range []string{"Xing", "Info"} {
		k := bytes.Index(first[:min(len(first), size, 64)], []byte(tag))
		if k < 0 {
			continue
		}
		d := first[k+8:]
		flags := first[k+7]
		if flags&1 != 0 {
			total = int64(binary.BigEndian.Uint32(d))
			d = d[4:]
		}
		if flags&2 != 0 {
			d = d[4:]
		}
		if flags&4 != 0 && len(d) >= 100 {
			contents, d = d[:100], d[100:]
		}
		if flags&8 != 0 {
			d = d[4:]
		}
		// Encoders say how much silence they put around the sound; the decoder adds 529 more
		// samples before it.
		if name := string(d[:4]); name == "LAME" || name == "Lavf" || name == "Lavc" {
			v := int64(d[21])<<16 | int64(d[22])<<8 | int64(d[23])
			before, after = v>>12+529, max(0, v&4095-529)
		}
		at += int64(size)
	}
	if bytes.Contains(first[:min(len(first), size, 64)], []byte("VBRI")) {
		at += int64(size)
	}
	done := func() (bool, error) {
		late := float64(before) / float64(rate)
		for i := range t.samples {
			t.samples[i].At -= late
		}
		t.Start, t.End = 0, t.End-late-float64(after)/float64(rate)
		f.sound(t)
		return true, ctx.Err()
	}
	end := f.reader.Size()
	_, disk := f.reader.(*Disk)
	_, memory := f.reader.(Memory)
	if disk || memory || end < 4<<20 {
		t.frames(at, func(at int64) (int64, int) {
			n, samples, r, _ := MPEGFrame(b.view(at, 4))
			if n == 0 || r != rate {
				// Damage, or a tag at the end.
				near := b.view(at, 8<<10)
				k := 1
				for ; k+4 <= len(near); k++ {
					if size, _, r, _ := MPEGFrame(near[k:]); size > 0 && r == rate {
						if next, _, r, _ := MPEGFrame(b.view(at+int64(k+size), 4)); next > 0 && r == rate {
							break
						}
						near = b.view(at, 8<<10)
					}
				}
				if k+4 > len(near) {
					return 0, 0
				}
				n, samples, _, _ = MPEGFrame(b.view(at+int64(k), 4))
				return int64(k + n), samples
			}
			if at+int64(n) > end {
				return 0, 0
			}
			return int64(n), samples
		})
		return done()
	}
	// Far away, reading every frame's header is downloading the file: its table of contents
	// says where each hundredth begins, and without one the rate is steady.
	duration := float64(total) * float64(samples) / float64(rate)
	if total == 0 {
		duration = float64(end-at) / (float64(size) * float64(rate) / float64(samples))
	}
	if contents == nil {
		t.pieces(at, end, float64(end-at)/duration, 1)
	} else {
		for i, c := range contents {
			to := end
			if i < 99 {
				to = at + (end-at)*int64(contents[i+1])/256
			}
			from := at + (end-at)*int64(c)/256
			if to > from {
				t.samples = append(t.samples, Sample{At: duration * float64(i) / 100, Offset: from, Size: int32(to - from), Key: true})
			}
		}
		t.index()
		t.End = duration
	}
	return done()
}
