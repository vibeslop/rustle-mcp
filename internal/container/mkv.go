package container

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
)

// Matroska and WebM (RFC 9559, RFC 8794). A file is a tree of elements, and its frames sit in
// clusters of a few seconds each. Only the clusters a call needs are read.

const (
	idEBML = 0x1a45dfa3
	idSeg  = 0x18538067
	idInfo = 0x1549a966
	idTrks = 0x1654ae6b
	idCues = 0x1c53bb6b
	idClus = 0x1f43b675
	idSeek = 0x114d9b74
	idTags = 0x1254c367
	idAtt  = 0x1941a469
	idChap = 0x1043a770
)

// unknown is the size of an element written before its end was known, as browsers record.
const unknown = math.MaxInt64

type element struct {
	id         uint32
	start, end int64
}

// elementAt reads an element's header at data[at:]; ok is false when it isn't whole.
func elementAt(data []byte, at int) (id uint32, size int64, header int, ok bool) {
	if at >= len(data) || data[at] == 0 {
		return 0, 0, 0, false
	}
	n := leading(data[at]) + 1
	if n > 4 || at+n >= len(data) {
		return 0, 0, 0, false
	}
	for _, b := range data[at : at+n] {
		id = id<<8 | uint32(b)
	}
	size, m, ok := vint(data, at+n)
	return id, size, n + m, ok
}

func leading(b byte) int {
	n := 0
	for b&0x80 == 0 && n < 8 {
		b <<= 1
		n++
	}
	return n
}

// vint is a number whose first byte says how long it is.
func vint(data []byte, at int) (value int64, n int, ok bool) {
	if at >= len(data) || data[at] == 0 {
		return 0, 0, false
	}
	n = leading(data[at]) + 1
	if at+n > len(data) {
		return 0, 0, false
	}
	value = int64(data[at]) & (1<<(8-n) - 1)
	for _, b := range data[at+1 : at+n] {
		value = value<<8 | int64(b)
	}
	if value == 1<<(7*n)-1 {
		value = unknown
	}
	return value, n, true
}

// each calls fn for the elements inside data.
func each(data []byte, fn func(id uint32, body []byte)) {
	for at := 0; at < len(data); {
		id, size, header, ok := elementAt(data, at)
		if !ok {
			return
		}
		at += header
		end := len(data)
		if size < int64(end-at) {
			end = at + int(size)
		}
		fn(id, data[at:end])
		at = end
	}
}

func whole(b []byte) int64 {
	v := int64(0)
	for _, x := range b[:min(8, len(b))] {
		v = v<<8 | int64(x)
	}
	return v
}

func float(b []byte) float64 {
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	}
	return 0
}

type matroska struct {
	file *File
	// scale is the seconds in one tick.
	scale float64
	// origin is the time the file starts at, on its own clock.
	origin float64
	// runs are stretches of whole clusters, each from one the file's cues point at to the next.
	runs []*run
	end  int64
}

type run struct {
	from, to int64
	at       float64
	mu       sync.Mutex
	read     bool
	samples  map[uint32][]Sample
}

func openMKV(ctx context.Context, f *File, head []byte) (bool, error) {
	if binary.BigEndian.Uint32(head) != idEBML {
		return false, nil
	}
	size := f.reader.Size()
	b := &buffered{ctx: ctx, r: f.reader, ahead: 64 << 10}
	next := func(at int64) (element, bool) {
		data := b.view(at, 12)
		id, length, header, ok := elementAt(data, 0)
		if !ok {
			return element{}, false
		}
		e := element{id: id, start: at + int64(header), end: size}
		if length < size-e.start {
			e.end = e.start + length
		} else if length == unknown {
			e.end = unknown
		}
		return e, true
	}
	header, ok := next(0)
	if !ok || header.end >= size {
		return false, ErrDamaged
	}
	segment, ok := next(header.end)
	if !ok || segment.id != idSeg {
		return false, ErrDamaged
	}
	m := &matroska{file: f, scale: 0.001, end: min(size, segment.end)}
	body := func(e element) []byte {
		if e.end-e.start > limit {
			return nil
		}
		data := make([]byte, e.end-e.start)
		n, _ := f.reader.ReadAt(ctx, data, e.start)
		return data[:n]
	}
	var cues []byte
	var duration float64
	seeks := map[uint32]int64{}
	read := func(e element) {
		switch e.id {
		case idInfo:
			each(body(e), func(id uint32, b []byte) {
				switch id {
				case 0x2ad7b1:
					m.scale = float64(whole(b)) / 1e9
				case 0x4489:
					duration = float(b)
				}
			})
		case idTrks:
			each(body(e), func(id uint32, b []byte) {
				if id == 0xae {
					if t := mkvTrack(b); t != nil {
						f.Tracks = append(f.Tracks, t)
					}
				}
			})
		case idCues:
			cues = body(e)
		case idSeek:
			each(body(e), func(_ uint32, b []byte) {
				var what uint32
				var where int64
				each(b, func(id uint32, b []byte) {
					switch id {
					case 0x53ab:
						what = uint32(whole(b))
					case 0x53ac:
						where = segment.start + whole(b)
					}
				})
				seeks[what] = where
			})
		}
	}
	// Everything before the first cluster, then the cues, which writers put at the end.
	first := int64(-1)
	for at := segment.start; at < m.end; {
		e, ok := next(at)
		if !ok {
			break
		}
		if e.id == idClus {
			first = at
			break
		}
		if e.end == unknown {
			return false, ErrDamaged
		}
		read(e)
		at = e.end
	}
	if first < 0 || len(f.Tracks) == 0 {
		return false, fmt.Errorf("%w: it holds no frames", ErrDamaged)
	}
	if at := seeks[idCues]; cues == nil && at > first && at < size {
		if e, ok := next(at); ok && e.id == idCues && e.end != unknown {
			read(e)
		}
	}
	m.cued(cues, segment.start, first)
	if len(m.runs) == 0 {
		m.walk(b, next, first)
	}
	for i, r := range m.runs {
		if r.to = m.end; i+1 < len(m.runs) {
			r.to = m.runs[i+1].from
		}
	}
	f.format = m
	if err := m.times(ctx, duration*m.scale); err != nil {
		return false, err
	}
	return true, nil
}

func mkvTrack(data []byte) *Track {
	t := &Track{Aspect: [2]int{1, 1}, Channels: 1, Rate: 8000}
	codec, kind := "", int64(0)
	var private []byte
	var displayWidth, displayHeight, unit int64
	encrypted, layout := false, ""
	each(data, func(id uint32, b []byte) {
		switch id {
		case 0xd7:
			t.number = uint32(whole(b))
		case 0x83:
			kind = whole(b)
		case 0x86:
			codec = strings.TrimRight(string(b), "\x00")
		case 0x63a2:
			private = b
		case 0x56aa:
			// What the encoder put before the sound, for decoders to settle on.
			t.lead = float64(whole(b)) / 1e9
		case 0x23e383:
			if ns := whole(b); ns > 0 {
				t.FPS = 1e9 / float64(ns)
			}
		case 0xe0:
			each(b, func(id uint32, b []byte) {
				switch id {
				case 0xb0:
					t.Width = int(whole(b))
				case 0xba:
					t.Height = int(whole(b))
				case 0x54b0:
					displayWidth = whole(b)
				case 0x54ba:
					displayHeight = whole(b)
				case 0x54b2:
					unit = whole(b)
				case 0x2eb524:
					layout = string(b)
				case 0x55b0:
					each(b, func(id uint32, b []byte) {
						switch id {
						case 0x55b1:
							t.Colors.Matrix = int(whole(b))
						case 0x55b9:
							t.Colors.Full = whole(b) == 2
						case 0x55ba:
							t.Colors.Transfer = int(whole(b))
						case 0x55bb:
							t.Colors.Primaries = int(whole(b))
						}
					})
				}
			})
		case 0xe1:
			each(b, func(id uint32, b []byte) {
				switch id {
				case 0xb5:
					t.Rate = int(float(b))
				case 0x9f:
					t.Channels = int(whole(b))
				case 0x6264:
					t.PCM.Bits = int(whole(b))
				}
			})
		case 0x6d80:
			each(b, func(_ uint32, b []byte) {
				each(b, func(id uint32, b []byte) {
					switch id {
					case 0x5034:
						// Header stripping: bytes every frame begins with are written once.
						each(b, func(id uint32, b []byte) {
							if id == 0x4255 {
								t.prefix = b
							}
						})
					case 0x5035:
						encrypted = true
					}
				})
			})
		}
	})
	switch kind {
	case 1:
		t.Kind = Video
		if displayWidth > 0 && displayHeight > 0 && unit <= 3 && t.Width > 0 && t.Height > 0 {
			h, v := displayWidth*int64(t.Height), displayHeight*int64(t.Width)
			// A display size is whole pixels, so one a pixel off is square.
			if r := float64(h) / float64(v); r < 0.99 || r > 1.01 {
				t.Aspect = [2]int{int(h), int(v)}
			}
		}
	case 2:
		t.Kind = Audio
		t.FPS = 0
	default:
		return nil
	}
	t.Config = private
	switch {
	case encrypted:
		t.Codec = "encrypted"
	case codec == "V_MPEG4/ISO/AVC":
		t.Codec = "h264"
	case codec == "V_MPEGH/ISO/HEVC":
		t.Codec = "hevc"
	case codec == "V_VP8", codec == "V_VP9", codec == "V_AV1", codec == "A_FLAC", codec == "A_VORBIS", codec == "A_ALAC":
		t.Codec = strings.ToLower(codec[2:])
	case codec == "A_OPUS":
		t.Codec, t.Rate = "opus", 48000
		if len(private) > 8 && string(private[:8]) == "OpusHead" {
			t.Config = private[8:]
		}
	case strings.HasPrefix(codec, "A_AAC"):
		t.Codec = "aac"
		if len(private) == 0 {
			t.Config = aacConfig(t.Rate, t.Channels)
		}
	case strings.HasPrefix(codec, "A_MPEG/"):
		t.Codec = "mp3"
	case codec == "A_AC3":
		t.Codec = "ac-3"
	case codec == "A_EAC3":
		t.Codec = "ec-3"
	case codec == "A_DTS":
		t.Codec = "DTS"
	case codec == "V_MPEG1", codec == "V_MPEG2":
		t.Codec = "mpeg2video"
	case strings.HasPrefix(codec, "V_MPEG4/ISO/"):
		t.Codec = "mpeg4"
	case codec == "V_MJPEG":
		t.Codec = "mjpeg"
	case codec == "V_PRORES":
		t.Codec = "prores"
	case codec == "V_UNCOMPRESSED":
		t.Codec = "raw"
		t.Config = rawConfig(layout, t.Width, t.Height, 0, false, nil)
	case codec == "V_MS/VFW/FOURCC":
		if t.picture(private) != nil {
			t.Codec = codec
		}
	case codec == "A_MS/ACM":
		if _, _, err := t.wave(private, binary.LittleEndian); err != nil {
			t.Codec = codec
		}
		t.Stream = false
	case strings.HasPrefix(codec, "A_PCM/"):
		t.Codec = "pcm"
		t.PCM.Float = strings.HasSuffix(codec, "FLOAT/IEEE")
		t.PCM.Big = strings.HasSuffix(codec, "INT/BIG")
		t.PCM.Unsigned = t.PCM.Bits == 8
	default:
		t.Codec = codec
	}
	return t
}

var aacRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// aacConfig is the AudioSpecificConfig of plain AAC-LC.
func aacConfig(rate, channels int) []byte {
	index := 4
	for i, r := range aacRates {
		if r == rate {
			index = i
		}
	}
	if channels == 8 {
		channels = 7
	}
	v := 2<<11 | index<<7 | channels<<3
	return []byte{byte(v >> 8), byte(v)}
}

// cued makes runs of the clusters the cues name for the first video track, or the first
// track of a file with none.
func (m *matroska) cued(cues []byte, segment, first int64) {
	if cues == nil {
		return
	}
	want := m.file.Tracks[0]
	if v := m.file.First(Video); v != nil {
		want = v
	}
	each(cues, func(_ uint32, point []byte) {
		at, position := 0.0, int64(-1)
		each(point, func(id uint32, b []byte) {
			switch id {
			case 0xb3:
				at = float64(whole(b)) * m.scale
			case 0xb7:
				track, cluster := uint32(0), int64(-1)
				each(b, func(id uint32, b []byte) {
					switch id {
					case 0xf7:
						track = uint32(whole(b))
					case 0xf1:
						cluster = segment + whole(b)
					}
				})
				if track == want.number {
					position = cluster
				}
			}
		})
		if position >= first && position < m.end {
			m.runs = append(m.runs, &run{from: position, at: at})
		}
	})
	sort.SliceStable(m.runs, func(i, j int) bool { return m.runs[i].from < m.runs[j].from })
	kept := m.runs[:0]
	for _, r := range m.runs {
		if len(kept) == 0 || kept[len(kept)-1].from != r.from {
			kept = append(kept, r)
		}
	}
	m.runs = kept
	// What comes before the first cue is a run too.
	if len(kept) > 0 && kept[0].from > first {
		m.runs = append([]*run{{from: first, at: math.Inf(-1)}}, kept...)
	}
}

// walk makes a run of every cluster, for a file without cues.
func (m *matroska) walk(b *buffered, next func(int64) (element, bool), first int64) {
	b.ahead = 4096
	for at := first; at < m.end; {
		e, ok := next(at)
		if !ok {
			return
		}
		if e.id == idClus {
			r := &run{from: at, at: math.Inf(-1)}
			if inner, ok := next(e.start); ok && inner.id == 0xe7 && inner.end < m.end {
				r.at = float64(whole(b.view(inner.start, int(inner.end-inner.start)))) * m.scale
			} else if n := len(m.runs); n > 0 {
				r.at = m.runs[n-1].at
			}
			m.runs = append(m.runs, r)
			if e.end == unknown {
				// Its end is where something begins that can't be inside it.
				at = e.start
				for at < m.end {
					inner, ok := next(at)
					if !ok {
						return
					}
					if top(inner.id) {
						break
					}
					at = min(inner.end, m.end)
				}
				continue
			}
		}
		if e.end == unknown {
			return
		}
		at = e.end
	}
}

func top(id uint32) bool {
	switch id {
	case idClus, idCues, idInfo, idTrks, idSeek, idTags, idAtt, idChap:
		return true
	}
	return false
}

// load reads a run's block headers. Their data is stepped over.
func (r *run) load(ctx context.Context, m *matroska) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read {
		return nil
	}
	samples := map[uint32][]Sample{}
	tracks := map[uint32]*Track{}
	for _, t := range m.file.Tracks {
		tracks[t.number] = t
	}
	// Frames of video are far apart, frames of audio close together: a small read ahead
	// takes several headers without reading what lies between.
	b := &buffered{ctx: ctx, r: m.file.reader, ahead: 2048}
	if _, local := m.file.reader.(*Disk); !local {
		b.ahead = 256 << 10
	}
	clock := 0.0
	block := func(at, end int64, key bool, simple bool) {
		// Damage in one block costs that block, not the file.
		defer func() { _ = recover() }()
		head := b.view(at, int(min(end-at, 512)))
		number, n, ok := vint(head, 0)
		t := tracks[uint32(number)]
		if !ok || t == nil || len(head) < n+3 {
			return
		}
		shown := (clock+float64(int16(binary.BigEndian.Uint16(head[n:]))))*m.scale - m.origin - t.lead
		flags := head[n+2]
		if simple {
			key = flags&0x80 != 0
		}
		key = key || t.Kind == Audio
		data := at + int64(n) + 3
		add := func(size int64, i int) {
			s := Sample{At: shown, Offset: data, Size: int32(size), Key: key}
			if i > 0 {
				s.At += float64(i) * packetSeconds(t)
			}
			samples[t.number] = append(samples[t.number], s)
			data += size
		}
		if flags&6 == 0 {
			add(end-data, 0)
			return
		}
		// Lacing packs several frames in a block.
		at2 := n + 3
		count := int(head[at2]) + 1
		at2++
		sizes := make([]int64, count)
		used := int64(0)
		switch flags >> 1 & 3 {
		case 1:
			for i := range count - 1 {
				for {
					x := head[at2]
					at2++
					sizes[i] += int64(x)
					if x != 255 {
						break
					}
				}
				used += sizes[i]
			}
		case 3:
			for i := range count - 1 {
				v, m, ok := vint(head, at2)
				if !ok {
					return
				}
				at2 += m
				if i > 0 {
					v = sizes[i-1] + v - (1<<(7*m-1) - 1)
				}
				sizes[i] = v
				used += v
			}
		}
		data = at + int64(at2)
		if flags>>1&3 == 2 {
			for i := range sizes {
				sizes[i] = (end - data) / int64(count)
			}
		} else {
			sizes[count-1] = end - data - used
		}
		for i, size := range sizes {
			if size < 0 {
				return
			}
			add(size, i)
		}
	}
	for at := r.from; at < r.to; {
		id, size, header, ok := elementAt(b.view(at, 12), 0)
		if !ok {
			break
		}
		start := at + int64(header)
		end := r.to
		if size < end-start {
			end = start + size
		}
		switch id {
		case idClus: // Step inside.
			at = start
			continue
		case 0xe7:
			clock = float64(whole(b.view(start, int(end-start))))
		case 0xa3:
			block(start, end, false, true)
		case 0xa0:
			// A group's block, and whether it refers to another.
			var from, to int64
			key := true
			for in := start; in < end; {
				id, size, header, ok := elementAt(b.view(in, 12), 0)
				if !ok {
					break
				}
				in += int64(header)
				if id == 0xa1 {
					from, to = in, min(end, in+size)
				} else if id == 0xfb {
					key = false
				}
				in += min(size, end-in)
			}
			if to > from {
				block(from, to, key, false)
			}
		}
		at = end
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.samples, r.read = samples, true
	return nil
}

// packetSeconds is how long one audio packet lasts, for frames that share a block.
func packetSeconds(t *Track) float64 {
	switch {
	case t.Kind == Video && t.FPS > 0:
		return 1 / t.FPS
	case t.Codec == "opus":
		return 0.02
	case t.Rate == 0:
		return 0
	case t.Codec == "mp3":
		return 1152 / float64(t.Rate)
	}
	return 1024 / float64(t.Rate)
}

// times finds where the file starts, how long it is and how fast its pictures come.
func (m *matroska) times(ctx context.Context, duration float64) error {
	f := m.file
	first := m.runs[0]
	if err := first.load(ctx, m); err != nil {
		return err
	}
	start := math.Inf(1)
	for _, t := range f.Tracks {
		t.samples = first.samples[t.number]
		t.index()
		if len(t.samples) > 0 {
			start = min(start, t.Start+t.lead)
		}
	}
	if math.IsInf(start, 1) {
		start = 0
	}
	last := m.runs[len(m.runs)-1]
	if duration == 0 {
		if err := last.load(ctx, m); err != nil {
			return err
		}
		for _, t := range f.Tracks {
			for _, s := range last.samples[t.number] {
				duration = max(duration, s.At+packetSeconds(t))
			}
		}
		duration -= start
	}
	for _, t := range f.Tracks {
		if n := len(t.samples); t.Kind == Video && n > 2 {
			shortest := math.Inf(1)
			var at []float64
			for _, s := range t.samples {
				at = append(at, s.At)
			}
			sort.Float64s(at)
			for i := 1; i < n; i++ {
				if d := at[i] - at[i-1]; d > 0 {
					shortest = min(shortest, d)
				}
			}
			average := float64(n-1) / (at[n-1] - at[0])
			// Times in whole milliseconds put 30 fps at 33 or 34 ms apart.
			if t.FPS == 0 {
				t.FPS = average
			}
			t.Peak = t.FPS
			if peak := 1 / (shortest + m.scale); peak > 2*average {
				t.Peak = peak
			}
		}
		t.samples, t.keys = nil, nil
		t.Start -= start
		t.End = duration
	}
	// Read again with times from the start.
	m.origin = start
	for _, r := range m.runs {
		r.read, r.samples = false, nil
		r.at -= start
	}
	f.Duration = duration
	return nil
}

func (m *matroska) span(ctx context.Context, t *Track, from, to float64) ([]Sample, error) {
	first := max(0, sort.Search(len(m.runs), func(i int) bool { return m.runs[i].at > from+0.001 })-1)
	for ; ; first-- {
		part := &Track{Kind: t.Kind}
		for _, r := range m.runs[first:] {
			// A cluster's frames can be shown a little before its own time.
			if r.at > to+1 {
				break
			}
			if err := r.load(ctx, m); err != nil {
				return nil, err
			}
			part.samples = append(part.samples, r.samples[t.number]...)
		}
		part.index()
		if first > 0 && (len(part.keys) == 0 || part.samples[part.keys[0]].At > from) {
			continue
		}
		a, b := part.reach(from, to)
		if a < 0 {
			return nil, nil
		}
		return part.samples[a : b+1], nil
	}
}

func (m *matroska) load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error) {
	return loadRuns(ctx, m.file.reader, t.prefix, samples)
}
