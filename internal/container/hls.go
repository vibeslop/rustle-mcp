package container

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// HLS (RFC 8216): a text file naming a video's segments, each a transport stream or a
// fragment of MP4 a few seconds long. Only the segments a call needs are fetched.

// Get fetches bytes [from, to) of a URL, or all of it when to is 0.
type Get func(ctx context.Context, url string, from, to int64) ([]byte, error)

// ErrLive is a playlist that is still growing.
var ErrLive = errors.New("a live stream")

type segment struct {
	url      string
	from, to int64
	at, long float64
	// cut is whether its clock may have nothing to do with the one before.
	cut  bool
	init *segment
	key  *key
	// number is what an encrypted segment without a vector of its own is decrypted with.
	number uint64
}

type key struct {
	url    string
	vector []byte
}

type playlist struct {
	get      Get
	segments []segment
	duration float64
	origin   float64 // the first segment's clock

	mu   sync.Mutex
	held map[int]*part
	keys map[string][]byte
	// used is the order parts were last wanted in.
	used []int
	size int
}

// part is a segment that was fetched.
type part struct {
	once sync.Once
	file *File
	err  error
}

type hls struct {
	lists map[*Track]*playlist
	// inner is each track's place among its segments' tracks of that kind.
	inner map[*Track]Kind
}

// attributes reads KEY=value,KEY="value".
func attributes(s string) map[string]string {
	out := map[string]string{}
	for s != "" {
		name, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		var value string
		if strings.HasPrefix(rest, `"`) {
			value, rest, _ = strings.Cut(rest[1:], `"`)
			_, rest, _ = strings.Cut(rest, ",")
		} else {
			value, rest, _ = strings.Cut(rest, ",")
		}
		out[strings.TrimSpace(name)] = value
		s = rest
	}
	return out
}

func resolve(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := b.Parse(ref)
	if err != nil {
		return ref
	}
	return r.String()
}

// OpenHLS opens a playlist. Of several qualities it takes the sharpest up to 1080 lines.
func OpenHLS(ctx context.Context, address string, get Get) (f *File, err error) {
	defer rescue(&err)
	text, err := get(ctx, address, 0, 0)
	if err != nil {
		return nil, err
	}
	video, sound := address, ""
	if bytes.Contains(text, []byte("#EXT-X-STREAM-INF")) {
		if video, sound = variant(address, text); video == "" {
			return nil, fmt.Errorf("%w: a playlist of nothing", ErrDamaged)
		}
		if text, err = get(ctx, video, 0, 0); err != nil {
			return nil, err
		}
	}
	main, err := readPlaylist(video, text, get)
	if err != nil {
		return nil, err
	}
	x := &hls{lists: map[*Track]*playlist{}, inner: map[*Track]Kind{}}
	f = &File{Duration: main.duration, format: x}
	add := func(p *playlist, only ...Kind) error {
		first, err := p.part(ctx, 0)
		if err != nil {
			return err
		}
		p.origin = first.Origin
		for _, t := range first.Tracks {
			if first.First(t.Kind) != t || f.First(t.Kind) != nil || (len(only) > 0 && t.Kind != only[0]) {
				continue
			}
			track := *t
			track.samples, track.keys, track.End = nil, nil, p.duration
			f.Tracks = append(f.Tracks, &track)
			x.lists[&track], x.inner[&track] = p, t.Kind
		}
		return nil
	}
	if sound != "" && sound != video {
		text, err := get(ctx, sound, 0, 0)
		if err != nil {
			return nil, err
		}
		p, err := readPlaylist(sound, text, get)
		if err != nil {
			return nil, err
		}
		if err := add(p, Audio); err != nil {
			return nil, err
		}
	}
	if err := add(main); err != nil {
		return nil, err
	}
	return f, nil
}

// variant chooses a quality from a master playlist, and its sound when that is apart.
func variant(address string, text []byte) (video, sound string) {
	type choice struct {
		url, group string
		lines      int
		bandwidth  float64
		common     bool
	}
	var best *choice
	sounds := map[string]string{}
	var next *choice
	better := func(a, b *choice) bool {
		if a.common != b.common {
			return a.common
		}
		if (a.lines <= 1080) != (b.lines <= 1080) {
			return a.lines <= 1080
		}
		if a.lines != b.lines {
			return a.lines > b.lines == (a.lines <= 1080)
		}
		return a.bandwidth > b.bandwidth
	}
	scan := bufio.NewScanner(bytes.NewReader(text))
	scan.Buffer(nil, 1<<20)
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if list, ok := strings.CutPrefix(line, "#EXT-X-STREAM-INF:"); ok {
			a := attributes(list)
			next = &choice{group: a["AUDIO"]}
			if _, h, ok := strings.Cut(a["RESOLUTION"], "x"); ok {
				next.lines, _ = strconv.Atoi(h)
			}
			next.bandwidth, _ = strconv.ParseFloat(a["BANDWIDTH"], 64)
			codecs := a["CODECS"]
			next.common = codecs == "" || strings.Contains(codecs, "avc1") || strings.Contains(codecs, "avc3")
		} else if list, ok := strings.CutPrefix(line, "#EXT-X-MEDIA:"); ok {
			a := attributes(list)
			if a["TYPE"] == "AUDIO" && a["URI"] != "" && (sounds[a["GROUP-ID"]] == "" || a["DEFAULT"] == "YES") {
				sounds[a["GROUP-ID"]] = resolve(address, a["URI"])
			}
		} else if line != "" && line[0] != '#' && next != nil {
			next.url = resolve(address, line)
			if best == nil || better(next, best) {
				best = next
			}
			next = nil
		}
	}
	if best == nil {
		return "", ""
	}
	return best.url, sounds[best.group]
}

func readPlaylist(address string, text []byte, get Get) (*playlist, error) {
	p := &playlist{get: get, held: map[int]*part{}, keys: map[string][]byte{}}
	if !bytes.HasPrefix(bytes.TrimSpace(bytes.TrimPrefix(text, []byte("\xef\xbb\xbf"))), []byte("#EXTM3U")) {
		return nil, fmt.Errorf("%w: not an HLS playlist", ErrUnknown)
	}
	var next segment
	var init *segment
	var lock *key
	ended := false
	number := uint64(0)
	position := int64(0)
	stretch := func(s string) (from, to int64) {
		size, at, ok := strings.Cut(s, "@")
		n, _ := strconv.ParseInt(size, 10, 64)
		from = position
		if ok {
			from, _ = strconv.ParseInt(at, 10, 64)
		}
		return from, from + n
	}
	scan := bufio.NewScanner(bytes.NewReader(text))
	scan.Buffer(nil, 1<<20)
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		tag, value, _ := strings.Cut(line, ":")
		switch tag {
		case "#EXTINF":
			length, _, _ := strings.Cut(value, ",")
			next.long, _ = strconv.ParseFloat(length, 64)
		case "#EXT-X-ENDLIST":
			ended = true
		case "#EXT-X-PLAYLIST-TYPE":
			ended = ended || value == "VOD"
		case "#EXT-X-MEDIA-SEQUENCE":
			number, _ = strconv.ParseUint(value, 10, 64)
		case "#EXT-X-DISCONTINUITY":
			next.cut = true
		case "#EXT-X-BYTERANGE":
			next.from, next.to = stretch(value)
			position = next.to
		case "#EXT-X-MAP":
			a := attributes(value)
			init = &segment{url: resolve(address, a["URI"]), key: lock}
			if r := a["BYTERANGE"]; r != "" {
				init.from, init.to = stretch(r)
			}
		case "#EXT-X-KEY":
			a := attributes(value)
			switch a["METHOD"] {
			case "NONE":
				lock = nil
			case "AES-128":
				lock = &key{url: resolve(address, a["URI"])}
				if v := strings.TrimPrefix(strings.ToLower(a["IV"]), "0x"); v != "" {
					lock.vector, _ = hex.DecodeString(fmt.Sprintf("%032s", v))
				}
			default:
				return nil, fmt.Errorf("%w: it is protected (%s)", ErrUnknown, a["METHOD"])
			}
		default:
			if line == "" || line[0] == '#' {
				continue
			}
			next.url, next.at, next.init, next.key, next.number = resolve(address, line), p.duration, init, lock, number
			p.segments = append(p.segments, next)
			p.duration += next.long
			number++
			next = segment{}
		}
	}
	if len(p.segments) == 0 {
		return nil, fmt.Errorf("%w: a playlist of nothing", ErrDamaged)
	}
	if !ended {
		return nil, ErrLive
	}
	return p, nil
}

func (p *playlist) fetch(ctx context.Context, s *segment) ([]byte, error) {
	data, err := p.get(ctx, s.url, s.from, s.to)
	if err != nil || s.key == nil {
		return data, err
	}
	p.mu.Lock()
	secret := p.keys[s.key.url]
	p.mu.Unlock()
	if secret == nil {
		if secret, err = p.get(ctx, s.key.url, 0, 0); err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.keys[s.key.url] = secret
		p.mu.Unlock()
	}
	cbc, err := aes.NewCipher(secret)
	if err != nil {
		return nil, fmt.Errorf("%w: a bad key", ErrDamaged)
	}
	vector := s.key.vector
	if vector == nil {
		vector = binary.BigEndian.AppendUint64(make([]byte, 8), s.number)
	}
	data = data[:len(data)&^15]
	if len(data) == 0 || len(vector) != 16 {
		return nil, ErrDamaged
	}
	cipher.NewCBCDecrypter(cbc, vector).CryptBlocks(data, data)
	if pad := int(data[len(data)-1]); pad > 0 && pad <= 16 {
		data = data[:len(data)-pad]
	}
	return data, nil
}

// partsHeld is how many bytes of segments are kept.
const partsHeld = 48 << 20

// part is a segment opened as a file of its own.
func (p *playlist) part(ctx context.Context, i int) (*File, error) {
	p.mu.Lock()
	s := p.held[i]
	if s == nil {
		s = &part{}
		p.held[i] = s
	}
	p.mu.Unlock()
	ctx = context.WithoutCancel(ctx) // Others may be waiting for the same segment.
	s.once.Do(func() {
		seg := &p.segments[i]
		data, err := p.fetch(ctx, seg)
		if err == nil && seg.init != nil {
			var head []byte
			if head, err = p.fetch(ctx, seg.init); err == nil {
				data = append(head[:len(head):len(head)], data...)
			}
		}
		if err == nil {
			s.file, err = Open(ctx, Memory(data))
		}
		s.err = err
		p.mu.Lock()
		defer p.mu.Unlock()
		if err != nil {
			delete(p.held, i)
			return
		}
		p.size += len(data)
		for n := 0; p.size > partsHeld && n < len(p.used); {
			old := p.used[n]
			if h := p.held[old]; h != nil && h.file != nil && old != i {
				p.size -= int(h.file.reader.Size())
				delete(p.held, old)
				p.used = append(p.used[:n], p.used[n+1:]...)
			} else {
				n++
			}
		}
		p.used = append(p.used, i)
	})
	return s.file, s.err
}

// A sample's Offset holds its segment above these bits, and its place in it below.
const segmentBits = 36

func (x *hls) span(ctx context.Context, t *Track, from, to float64) ([]Sample, error) {
	p, kind := x.lists[t], x.inner[t]
	covering := func(at float64) int {
		return max(0, sort.Search(len(p.segments), func(i int) bool { return p.segments[i].at > at+0.001 })-1)
	}
	first, last := covering(from), covering(to)
	files := make([]*File, len(p.segments))
	for ; ; first-- {
		// The segments are fetched side by side.
		var wait sync.WaitGroup
		errs := make([]error, last-first+1)
		slots := make(chan struct{}, 6)
		for i := first; i <= last; i++ {
			if files[i] == nil {
				wait.Go(func() {
					slots <- struct{}{}
					files[i], errs[i-first] = p.part(ctx, i)
					<-slots
				})
			}
		}
		wait.Wait()
		if err := errors.Join(errs...); err != nil {
			for _, e := range errs {
				if e != nil {
					return nil, e
				}
			}
		}
		joined := &Track{Kind: kind}
		for i := first; i <= last; i++ {
			inner := files[i].First(kind)
			if inner == nil {
				continue
			}
			samples, err := files[i].Span(ctx, inner, math.Inf(-1), math.Inf(1))
			if err != nil {
				return nil, err
			}
			// The segment's own clock is exact where it goes on from the first one's.
			at := p.segments[i].at
			if exact := files[i].Origin - p.origin; math.Abs(exact-at) < 1 {
				at = exact
			}
			for _, s := range samples {
				s.At += at
				s.Offset |= int64(i) << segmentBits
				joined.samples = append(joined.samples, s)
			}
		}
		joined.index()
		if first > 0 && (len(joined.keys) == 0 || joined.samples[joined.keys[0]].At > from) {
			continue
		}
		a, b := joined.reach(from, to)
		if a < 0 {
			return nil, nil
		}
		return joined.samples[a : b+1], nil
	}
}

func (x *hls) load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error) {
	p, kind := x.lists[t], x.inner[t]
	var out [][]byte
	for i := 0; i < len(samples); {
		number := int(samples[i].Offset >> segmentBits)
		var inside []Sample
		for ; i < len(samples) && int(samples[i].Offset>>segmentBits) == number; i++ {
			s := samples[i]
			s.Offset &= 1<<segmentBits - 1
			inside = append(inside, s)
		}
		f, err := p.part(ctx, number)
		if err != nil {
			return nil, err
		}
		data, err := f.Load(ctx, f.First(kind), inside)
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
	}
	return out, nil
}
