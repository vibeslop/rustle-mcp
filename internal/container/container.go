// Package container reads the files that video and audio come in: which tracks they hold,
// when each frame is shown and where its bytes are. It decodes nothing.
//
// A file is described from its own index and headers, and only the frames a call wants are
// read, so that looking at one moment of an hour-long file, or of one on a web server, costs
// what the moment costs.
package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
)

// ErrUnknown is a file in none of the formats this package reads.
var ErrUnknown = errors.New("not a known media format")

// ErrDamaged is a file whose index or headers contradict themselves.
var ErrDamaged = errors.New("damaged media file")

// Reader is a file's bytes, wherever they are. ReadAt follows io.ReaderAt.
type Reader interface {
	ReadAt(ctx context.Context, p []byte, offset int64) (int, error)
	Size() int64
}

type Kind uint8

const (
	Video Kind = iota
	Audio
)

// Track is one stream of a file.
type Track struct {
	Kind Kind
	// Codec is h264, hevc, vp8, vp9, av1, mpeg4, mpeg2video, prores, mjpeg, png, gif, raw, aac,
	// mp3 (any layer), ac-3, alac, opus, vorbis, flac or pcm, else the name
	// the file gives it.
	Codec string
	// Config is what the codec's decoder starts from: the avcC, hvcC or AudioSpecificConfig.
	Config []byte
	// Width and Height are the size the frames are stored in. Shown square, one stored pixel
	// is Aspect[0] wide and Aspect[1] high; Turn is the quarter turns clockwise to show them
	// upright.
	Width, Height int
	Aspect        [2]int
	Turn          int
	// Colors is what the file says of the video's colors. A stream that says so itself goes
	// first.
	Colors Colors
	// FPS is the average frame rate, and Peak the rate of the closest two frames.
	FPS, Peak      float64
	Rate, Channels int
	PCM            PCM
	// Start and End are when the track is shown, in seconds from the file's start.
	Start, End float64
	// Stream is audio whose samples are pieces of one byte stream, cut anywhere: ADTS or MPEG
	// audio frames have to be found in them.
	Stream bool

	number uint32
	// samples are every sample, in decoding order, for formats that index them all.
	samples []Sample
	keys    []int32
	prefix  []byte
	lead    float64
}

// Colors are the codes of ISO/IEC 23091-2: 0 or 2 where the file doesn't say.
type Colors struct {
	Matrix, Transfer, Primaries int
	// Full is whether luma spans 0 to 255 instead of 16 to 235.
	Full bool
}

// PCM is how uncompressed audio is stored.
type PCM struct {
	Bits       int
	Float, Big bool
	// Unsigned is 8-bit samples around 128. Law is 'a' or 'u' for G.711's two codes.
	Unsigned bool
	Law      byte
}

// Sample is one frame's bytes: a coded picture or an audio packet.
type Sample struct {
	// At is when it is shown, in seconds from the file's start.
	At     float64
	Offset int64
	Size   int32
	Key    bool
	// rest is how much of it is left in the packet it begins in, for program streams.
	rest uint16
	// Hidden is a sample that is decoded for the ones after it but never shown, as in a
	// trimmed phone video.
	Hidden bool
}

// File is an opened media file. It is safe for concurrent use.
type File struct {
	Tracks []*Track
	// Duration is in seconds; 0 when the file doesn't say and it isn't known yet.
	Duration float64
	// Origin is the time on the file's own clock that is taken as its start.
	Origin float64
	reader Reader
	format format
}

// format is what each container does its own way.
type format interface {
	// span is what File.Span returns.
	span(ctx context.Context, t *Track, from, to float64) ([]Sample, error)
	// load is the bytes of samples.
	load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error)
}

// First is the file's first track of a kind, or nil.
func (f *File) First(kind Kind) *Track {
	for _, t := range f.Tracks {
		if t.Kind == kind {
			return t
		}
	}
	return nil
}

// Span is the samples to decode to show a track from one time to another, in decoding order:
// from the last keyframe shown at or before `from`, to the last sample shown at or before
// `to`. Before the first keyframe it starts at the first. The samples are only read.
func (f *File) Span(ctx context.Context, t *Track, from, to float64) (samples []Sample, err error) {
	defer rescue(&err)
	return f.format.span(ctx, t, from, to)
}

// Load is the bytes of each sample.
func (f *File) Load(ctx context.Context, t *Track, samples []Sample) (data [][]byte, err error) {
	defer rescue(&err)
	return f.format.load(ctx, t, samples)
}

// rescue turns the out-of-range read of a corrupt table into an error.
func rescue(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: %v", ErrDamaged, r)
	}
}

// Open reads what a file holds.
func Open(ctx context.Context, r Reader) (f *File, err error) {
	defer rescue(&err)
	head := make([]byte, 4096)
	n, err := r.ReadAt(ctx, head, 0)
	if n < 12 {
		if err == nil || errors.Is(err, io.EOF) {
			err = ErrUnknown
		}
		return nil, err
	}
	head = head[:n]
	f = &File{reader: r}
	for _, open := range []func(context.Context, *File, []byte) (bool, error){openMP4, openMKV, openAVI, openWAV, openAU, openCAF, openTS, openPS, openFLV, openGIF, openFLAC, openOgg, openADTS, openDolby, openMP3} {
		ok, err := open(ctx, f, head)
		if err != nil {
			return nil, err
		}
		if ok {
			return f, nil
		}
	}
	return nil, ErrUnknown
}

// indexed is a format whose tracks hold all their samples in memory.
type indexed struct{ reader Reader }

func (x indexed) span(_ context.Context, t *Track, from, to float64) ([]Sample, error) {
	first, last := t.reach(from, to)
	if first < 0 {
		return nil, nil
	}
	return t.samples[first : last+1], nil
}

// reach is the indices Span covers; -1 when there is nothing.
func (t *Track) reach(from, to float64) (first, last int) {
	if len(t.samples) == 0 || len(t.keys) == 0 {
		return -1, -1
	}
	// Keyframes are shown in the order they are decoded in.
	k := sort.Search(len(t.keys), func(i int) bool { return t.samples[t.keys[i]].At > from })
	first = int(t.keys[max(0, k-1)])
	last = -1
	to = max(to, t.samples[first].At)
	// A sample can be decoded well before it is shown, so the end isn't where the first
	// later time is; past the second keyframe after it, everything is later.
	later := 0
	for i := first; i < len(t.samples); i++ {
		s := &t.samples[i]
		if s.Hidden {
			continue
		}
		if s.At <= to {
			last = i
		} else if s.Key {
			if later++; later == 2 {
				break
			}
		}
	}
	if last < 0 {
		return -1, -1
	}
	return first, last
}

func (x indexed) load(ctx context.Context, t *Track, samples []Sample) ([][]byte, error) {
	return loadRuns(ctx, x.reader, t.prefix, samples)
}

// near is how far apart two samples may be and still be read in one go: the bytes between
// them, the other track's as a rule, cost less than another request.
const near = 128 << 10

// loadRuns reads samples whose bytes are whole in the file, neighbours together. A sample
// that can't be in the file, by a damaged entry of its index, comes back empty.
func loadRuns(ctx context.Context, r Reader, prefix []byte, samples []Sample) ([][]byte, error) {
	size := r.Size()
	order := make([]int, 0, len(samples))
	for i, s := range samples {
		if s.Offset >= 0 && s.Offset < size && s.Size >= 0 {
			order = append(order, i)
		}
	}
	if len(order) == 0 && len(samples) > 0 {
		return nil, fmt.Errorf("%w: samples past its end", ErrDamaged)
	}
	slices.SortStableFunc(order, func(a, b int) int { return int(min(1, max(-1, samples[a].Offset-samples[b].Offset))) })
	out := make([][]byte, len(samples))
	for i := 0; i < len(order); {
		from := samples[order[i]].Offset
		end := from + int64(samples[order[i]].Size)
		j := i + 1
		for ; j < len(order); j++ {
			s := samples[order[j]]
			if s.Offset > end+near || s.Offset+int64(s.Size)-from > 32<<20 {
				break
			}
			end = max(end, s.Offset+int64(s.Size))
		}
		end = min(end, size)
		block := make([]byte, end-from)
		if n, err := r.ReadAt(ctx, block, from); n < len(block) {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		for ; i < j; i++ {
			s := samples[order[i]]
			a := min(int64(len(block)), s.Offset-from)
			b := min(int64(len(block)), a+int64(s.Size))
			data := block[a:b:b]
			if len(prefix) > 0 {
				data = append(slices.Clone(prefix), data...)
			}
			out[order[i]] = data
		}
	}
	return out, nil
}

// index fills in what a track's samples say: keyframes, times and rates.
func (t *Track) index() {
	t.keys = t.keys[:0]
	first, last := math.Inf(1), math.Inf(-1)
	shown := 0
	for i := range t.samples {
		s := &t.samples[i]
		if s.Key {
			t.keys = append(t.keys, int32(i))
		}
		if !s.Hidden {
			shown++
			first, last = min(first, s.At), max(last, s.At)
		}
	}
	if shown > 0 {
		t.Start = first
		t.End = max(t.End, last)
	}
}

// align moves the tracks so that the earliest begins at zero.
func (f *File) align() {
	start := math.Inf(1)
	for _, t := range f.Tracks {
		if t.End > t.Start || len(t.samples) > 0 {
			start = min(start, t.Start)
		}
	}
	if math.IsInf(start, 1) || start == 0 {
		return
	}
	f.Origin = start
	for _, t := range f.Tracks {
		t.Start -= start
		t.End -= start
		for i := range t.samples {
			t.samples[i].At -= start
		}
	}
}

// Disk is a file on this machine. It is opened for each read, so that a cached index keeps
// no file open: Windows refuses to delete or replace an open one.
type Disk struct {
	Path string
	size int64
}

func NewDisk(path string) (*Disk, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return &Disk{Path: path, size: info.Size()}, nil
}

func (d *Disk) Size() int64 { return d.size }

func (d *Disk) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f, err := os.Open(d.Path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.ReadAt(p, offset)
}

// Memory is a file held in memory.
type Memory []byte

func (m Memory) Size() int64 { return int64(len(m)) }

func (m Memory) ReadAt(_ context.Context, p []byte, offset int64) (int, error) {
	if offset < 0 || offset >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[offset:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// buffered reads a file front to back, or in short hops, with few reads of the file itself.
type buffered struct {
	ctx  context.Context
	r    Reader
	at   int64
	data []byte
	// ahead is how much one read takes.
	ahead int
}

// view is n bytes at offset, fewer at the end of the file, valid until the next call.
func (b *buffered) view(offset int64, n int) []byte {
	if offset < b.at || offset+int64(n) > b.at+int64(len(b.data)) {
		want := int64(max(n, b.ahead))
		want = min(want, b.r.Size()-offset)
		if want <= 0 || offset < 0 {
			return nil
		}
		if int64(cap(b.data)) < want {
			b.data = make([]byte, want)
		}
		b.data = b.data[:want]
		got, _ := b.r.ReadAt(b.ctx, b.data, offset)
		b.at, b.data = offset, b.data[:got]
	}
	from := offset - b.at
	return b.data[from:min(int64(len(b.data)), from+int64(n))]
}
