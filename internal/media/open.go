// Package media decodes frames and sound and lays frames out as contact sheets.
//
// Everything is done in this process: internal/container finds a moment's bytes in the file,
// internal/codec decodes them and internal/picture makes the images.
package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/aac"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/ac3"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/alac"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/av1"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/flac"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/h264"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/hevc"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mp3"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg2"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg4"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/opus"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/prores"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/still"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/vorbis"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/vp8"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/vp9"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

var videoDecoders = map[string]func(config []byte) (codec.Video, error){
	"av1":        av1.New,
	"flv1":       mpeg4.Flash,
	"gif":        still.GIF,
	"h263":       mpeg4.H263,
	"h264":       h264.New,
	"hevc":       hevc.New,
	"mjpeg":      still.JPEG,
	"mpeg2video": mpeg2.New,
	"mpeg4":      mpeg4.New,
	"png":        still.PNG,
	"prores":     prores.New,
	"raw":        still.Raw,
	"vp8":        vp8.New,
	"vp9":        vp9.New,
}

var audioDecoders = map[string]func(config []byte) (codec.Audio, error){
	"aac":    aac.New,
	"ac-3":   ac3.New,
	"ec-3":   ac3.New,
	"alac":   alac.New,
	"flac":   flac.New,
	"mp3":    mp3.New,
	"opus":   opus.New,
	"vorbis": vorbis.New,
}

var remote = regexp.MustCompile(`(?i)^https?:`)

// files are the opened files of recent calls: what an index says is worth keeping, the
// file itself is not.
var files = struct {
	sync.Mutex
	known map[string]*openFile
	order []string
}{known: map[string]*openFile{}}

type openFile struct {
	file *container.File
	at   time.Time
}

// A server's file can change under the same address.
const remoteLife = 10 * time.Minute

var opening rustle.Flight[*container.File]

// open reads what a file, media URL or HLS playlist holds.
func open(ctx context.Context, input string) (*container.File, error) {
	key := input
	far := remote.MatchString(input)
	if !far {
		info, err := os.Stat(input)
		if err != nil {
			return nil, unreadable(ctx, err)
		}
		key = fmt.Sprintf("%s:%d:%d", input, info.Size(), info.ModTime().UnixNano())
	}
	files.Lock()
	known := files.known[key]
	files.Unlock()
	if known != nil && (!far || time.Since(known.at) < remoteLife) {
		return known.file, nil
	}
	return opening.Do(ctx, key, func() (*container.File, error) {
		// Shared work: one caller's cancellation must not fail the others.
		own := context.WithoutCancel(ctx)
		f, err := read(own, input, far)
		if err != nil {
			return nil, unreadable(own, err)
		}
		if len(f.Tracks) == 0 {
			return nil, rustle.Fail("The source contains no video or audio track.", "UNSUPPORTED_MEDIA", "Check that the file plays in a media player, or pass another source.")
		}
		files.Lock()
		defer files.Unlock()
		if files.known[key] == nil {
			files.order = append(files.order, key)
		}
		files.known[key] = &openFile{f, time.Now()}
		for len(files.order) > 24 {
			delete(files.known, files.order[0])
			files.order = files.order[1:]
		}
		return f, nil
	})
}

func read(ctx context.Context, input string, far bool) (*container.File, error) {
	if !far {
		disk, err := container.NewDisk(input)
		if err != nil {
			return nil, err
		}
		return container.Open(ctx, disk)
	}
	path, _, _ := strings.Cut(input, "?")
	if !strings.HasSuffix(strings.ToLower(path), ".m3u8") {
		file, err := fetch.Open(ctx, input)
		if err != nil {
			return nil, err
		}
		f, err := container.Open(ctx, file)
		if !errors.Is(err, container.ErrUnknown) {
			return f, err
		}
		// Playlists are also served under names that don't say so.
		head := make([]byte, 16)
		n, _ := file.ReadAt(ctx, head, 0)
		if !strings.Contains(string(head[:n]), "#EXTM3U") {
			return nil, err
		}
	}
	return container.OpenHLS(ctx, input, func(ctx context.Context, url string, from, to int64) ([]byte, error) {
		o := fetch.Options{What: "the media host", Limit: 256 << 20, Timeout: time.Minute}
		if to > 0 {
			o.Headers = map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", from, to-1)}
		}
		r, err := fetch.Get(ctx, url, o)
		if err != nil {
			return nil, err
		}
		if to > 0 && r.Status == 200 && int64(len(r.Body)) >= to {
			return r.Body[from:to], nil
		}
		return r.Body, nil
	})
}

// Forget drops what is kept of opened files.
func Forget() {
	files.Lock()
	defer files.Unlock()
	clear(files.known)
	files.order = nil
}

// unreadable says why a file couldn't be opened or decoded.
func unreadable(ctx context.Context, err error) error {
	if _, ok := rustle.AsError(err); ok {
		return err
	}
	switch {
	case ctx.Err() != nil:
		return rustle.Cancelled()
	case errors.Is(err, os.ErrNotExist):
		return rustle.Fail("The file is gone.", "SOURCE_NOT_FOUND", "Check the path.")
	case errors.Is(err, os.ErrPermission):
		return rustle.Fail("The file can't be read: permission denied.", "ACCESS_DENIED", "Ask the user to allow access to it, or pass a copy elsewhere.")
	case errors.Is(err, container.ErrLive):
		return rustle.Fail("This is a live stream that is still running.", "UNSUPPORTED_MEDIA", "Pass a finished recording.")
	case errors.Is(err, container.ErrUnknown), errors.Is(err, codec.ErrUnsupported):
		return rustle.Fail("Rustle can't decode this file: "+err.Error()+".", "UNSUPPORTED_MEDIA", convert)
	}
	return rustle.Fail("Media decoding failed: "+err.Error()+". The file may be damaged or still being written.",
		"DECODE_FAILED", "Check that the file plays in a media player, then retry.")
}

const convert = "Pass another copy of it: MP4 with H.264 video and AAC sound always works."

// names are codecs as people write them.
var names = map[string]string{"h264": "H.264", "hevc": "HEVC (H.265)", "vp8": "VP8", "vp9": "VP9", "av1": "AV1", "aac": "AAC", "mp3": "MP3",
	"opus": "Opus", "vorbis": "Vorbis", "flac": "FLAC", "alac": "Apple Lossless", "ac-3": "Dolby Digital", "ec-3": "Dolby Digital Plus",
	"mpeg2video": "MPEG-2", "mpeg4": "MPEG-4 Part 2", "mp4v": "MPEG-4 Part 2", "encrypted": "copy protection"}

func unsupported(t *container.Track) error {
	name := names[t.Codec]
	if name == "" {
		name = strings.TrimSpace(t.Codec)
	}
	what := "video"
	if t.Kind == container.Audio {
		what = "sound"
	}
	return rustle.Fail("This file's "+what+" is "+name+", which Rustle can't decode.", "UNSUPPORTED_MEDIA", convert)
}

// Probe is what a file holds.
type Probe struct {
	Duration float64
	HasVideo bool
	HasAudio bool
	// Width and Height are the display size, upright and in square pixels.
	Width, Height int
	FPS           float64
	SampleRate    int
	Channels      int
}

// Describe reads a source's duration, tracks, display size and frame rate.
func Describe(ctx context.Context, input string) (*Probe, error) {
	f, err := open(ctx, input)
	if err != nil {
		return nil, err
	}
	if !(f.Duration > 0 && f.Duration <= 24*3600) {
		return nil, rustle.Fail("The media duration is missing or longer than 24 hours.", "UNSUPPORTED_MEDIA", "Pass a finished recording under 24 hours.")
	}
	p := &Probe{Duration: f.Duration}
	if v := f.First(container.Video); v != nil {
		p.HasVideo = true
		if p.Width, p.Height, err = shape(ctx, f, v); err != nil {
			return nil, err
		}
		if p.Width*p.Height > 40_000_000 {
			return nil, rustle.Fail("The video dimensions exceed the decoding limit.", "UNSUPPORTED_MEDIA", "Pass a video under 40 megapixels.")
		}
		p.FPS = FrameRate(v.FPS, v.Peak)
	}
	if a := f.First(container.Audio); a != nil {
		p.HasAudio, p.SampleRate, p.Channels = true, a.Rate, a.Channels
	}
	return p, nil
}

// shape is a track's display size. Some files have it, or the shape of a pixel, only in the
// pictures.
func shape(ctx context.Context, f *container.File, t *container.Track) (width, height int, err error) {
	width, height = t.Width, t.Height
	a := t.Aspect
	if width == 0 || height == 0 || a[0] == 0 {
		p, _, err := first(ctx, f, t)
		if err != nil {
			return 0, 0, err
		}
		width, height = p.Width, p.Height
		if a[0] == 0 && p.Aspect[0] < 4*p.Aspect[1] && p.Aspect[1] < 4*p.Aspect[0] {
			a = p.Aspect
		}
	}
	if a[0] != a[1] && a[0] > 0 && a[1] > 0 {
		width = max(1, int(rustle.Round(float64(width)*float64(a[0])/float64(a[1]))))
	}
	if t.Turn&1 == 1 {
		width, height = height, width
	}
	return width, height, nil
}

// FrameRate is the rate a video's frames change at, from its average rate and its peak
// (the shortest frame interval). Variable-rate video, such as a screen recording that holds
// a frame while nothing moves, averages far below its peak; the average taken as the frame
// interval capped a 1.6 s recording's fps at 0.155 and its sheet at one frame. Only a peak
// well above the average counts, and one above 240 fps is a stray timestamp.
func FrameRate(average, peak float64) float64 {
	if peak > 2.5*average && peak <= 240 {
		return peak
	}
	return average
}

var pool struct {
	sync.Once
	s *rustle.Semaphore
}

// Decoders bounds concurrent decoders so a fan-out of parallel agents can't
// oversubscribe the CPU.
func Decoders(s *rustle.Settings) *rustle.Semaphore {
	pool.Do(func() { pool.s = rustle.NewSemaphore(s.Workers) })
	return pool.s
}

// Fit fits (width, height) inside a box without enlarging; at least 1 px each way.
func Fit(width, height, maxWidth, maxHeight int) [2]int {
	scale := math.Min(1, math.Min(float64(maxWidth)/float64(width), float64(maxHeight)/float64(height)))
	return [2]int{max(1, int(rustle.Round(float64(width)*scale))), max(1, int(rustle.Round(float64(height)*scale)))}
}

// CropPixels is the crop in source pixels, at least one pixel each way.
func CropPixels(native [2]int, crop [4]float64) [4]int {
	W, H := float64(native[0]), float64(native[1])
	x := math.Min(W-1, rustle.Round(crop[0]*W))
	y := math.Min(H-1, rustle.Round(crop[1]*H))
	w := math.Max(1, math.Min(W-x, rustle.Round((crop[0]+crop[2])*W)-x))
	h := math.Max(1, math.Min(H-y, rustle.Round((crop[1]+crop[3])*H)-y))
	return [4]int{int(x), int(y), int(w), int(h)}
}
