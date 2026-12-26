package media

import (
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/container"
	"github.com/vibeslop/rustle-mcp/v2/internal/picture"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// A frame can only be decoded from the keyframe before it on, which in web video can be 8 s
// and 250 frames back. Far-apart overview samples therefore take a keyframe near their time.
// The rest are sorted by the keyframe they start from, each such group is decoded once by
// one decoder, and the groups run side by side.

// Input is what frames are decoded from.
type Input struct {
	Input string
	// Offset is the timeline time of the file's first frame; 0 except for a window of a
	// longer video.
	Offset float64
	// Native is the display size of the video.
	Native [2]int
	FPS    float64
	// Full also returns each frame at display size (Sampled.Full).
	Full bool
	// Crop is [x, y, width, height] as fractions of the frame: cells show only this region.
	Crop *[4]float64
}

// Sampled is a decoded cell, with the frame at display size when Input.Full asked for it.
type Sampled struct {
	Frame
	Full *Frame
}

// tolerance: listed times are rounded to 0.01 s; a frame this close before a time counts as at it.
const tolerance = 0.0051

// keyframeSpacing: overview samples this far apart may move to a keyframe.
const keyframeSpacing = 2

// SampleOptions are how frames of one call are decoded.
type SampleOptions struct {
	Settings *rustle.Settings
	// OnFrame sees each cell as soon as it is decoded, while later ones still decode.
	OnFrame func(*Frame)
	// Spacing is the time between samples.
	Spacing float64
	// Overview lets a sample move up to half the spacing, staying inside [Floor, Ceiling],
	// to land on a keyframe: the frame is real and labelled with its own time, just off the grid.
	Overview bool
	Floor    float64
	Ceiling  float64
}

// DecodedFrame is one frame, and the size its region had before scaling.
type DecodedFrame struct {
	Frame
	Native [2]int
}

// group is the frames wanted that one keyframe leads to.
type group struct {
	// samples are what to decode, in order, from the keyframe to the last wanted frame.
	samples []container.Sample
	// wanted are the times wanted, by the samples' places.
	wanted map[int]bool
}

// video is an opened video track.
type video struct {
	file  *container.File
	track *container.Track
}

func openVideo(ctx context.Context, input string) (*video, error) {
	f, err := open(ctx, input)
	if err != nil {
		return nil, err
	}
	t := f.First(container.Video)
	if t == nil {
		return nil, rustle.NoVideoTrack("")
	}
	if videoDecoders[t.Codec] == nil {
		return nil, unsupported(t)
	}
	return &video{f, t}, nil
}

// lead is the samples that decoding the frame on screen at `at` takes, and that frame's
// place among them.
func (v *video) lead(ctx context.Context, at float64) ([]container.Sample, int, error) {
	samples, err := v.file.Span(ctx, v.track, at, at)
	if err != nil {
		return nil, 0, unreadable(ctx, err)
	}
	// Among them are frames shown later, which the ones before them refer to.
	best, next := -1, -1
	for i, s := range samples {
		switch {
		case s.Hidden:
		case s.At <= at:
			if best < 0 || s.At > samples[best].At {
				best = i
			}
		case next < 0 || s.At < samples[next].At:
			next = i
		}
	}
	if best < 0 { // The video starts later.
		if best = next; best < 0 {
			return nil, 0, nil
		}
	}
	// What is decoded after it isn't needed: a frame's references come before it.
	return samples[:best+1], best, nil
}

// keyframe is the keyframe an overview time may move to: the one at or before it if no
// earlier than half the spacing, else the next one if within half the spacing.
func (v *video) keyframe(ctx context.Context, at, earliest, latest float64) ([]container.Sample, error) {
	for _, t := range []float64{at, latest} {
		if t < at {
			continue
		}
		samples, err := v.file.Span(ctx, v.track, t+tolerance, t+tolerance)
		if err != nil {
			return nil, unreadable(ctx, err)
		}
		if len(samples) > 0 && !samples[0].Hidden && samples[0].At >= earliest-tolerance && samples[0].At <= latest+tolerance {
			return samples[:1], nil
		}
	}
	return nil, nil
}

// Sample decodes frames for `times`, sorted, with repeats of one frame dropped.
func Sample(ctx context.Context, source *Input, times []float64, size [2]int, o *SampleOptions) ([]*Sampled, error) {
	v, err := openVideo(ctx, source.Input)
	if err != nil {
		return nil, err
	}
	step := 0.0
	if source.FPS > 0 {
		step = 1 / source.FPS
	}
	groups := map[int64]*group{}
	var order []*group
	for _, time := range times {
		at := time - source.Offset
		var samples []container.Sample
		place := 0
		if o.Overview && o.Spacing >= keyframeSpacing {
			earliest := math.Max(o.Floor, time-o.Spacing/2) - source.Offset
			latest := math.Min(o.Ceiling-step, time+o.Spacing/2) - source.Offset
			if samples, err = v.keyframe(ctx, at, earliest, latest); err != nil {
				return nil, err
			}
		}
		if samples == nil {
			if samples, place, err = v.lead(ctx, at+tolerance); err != nil {
				return nil, err
			}
		}
		if samples == nil {
			continue
		}
		g := groups[samples[0].Offset]
		if g == nil {
			g = &group{wanted: map[int]bool{}}
			groups[samples[0].Offset] = g
			order = append(order, g)
		}
		if len(samples) > len(g.samples) {
			g.samples = samples
		}
		g.wanted[place] = true
	}
	var mu sync.Mutex
	var frames []*Sampled
	err = v.decode(ctx, order, o.Settings, func(p *codec.Picture, at float64) {
		at = math.Max(0, at+source.Offset)
		s := &Sampled{Frame: Frame{At: at, Width: size[0], Height: size[1], memo: &measures{},
			RGB: picture.Render(p, picture.View{Crop: source.Crop, Turn: v.track.Turn, Width: size[0], Height: size[1]})}}
		if source.Full {
			w, h := source.Native[0], source.Native[1]
			s.Full = &Frame{At: at, Width: w, Height: h, RGB: picture.Render(p, picture.View{Turn: v.track.Turn, Width: w, Height: h})}
		}
		if o.OnFrame != nil {
			o.OnFrame(&s.Frame)
		}
		mu.Lock()
		frames = append(frames, s)
		mu.Unlock()
	})
	if err != nil && (len(frames) == 0 || ctx.Err() != nil) {
		return nil, err
	}
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].At < frames[j].At })
	var out []*Sampled
	for i, f := range frames {
		if i == 0 || f.At-frames[i-1].At > 0.0005 {
			out = append(out, f)
		}
	}
	return out, nil
}

// FrameAt decodes the frame on screen at `at`; after the last frame, that last frame.
func FrameAt(ctx context.Context, source *Input, at float64, size [2]int, crop *[4]float64, s *rustle.Settings) (*DecodedFrame, error) {
	v, err := openVideo(ctx, source.Input)
	if err != nil {
		return nil, err
	}
	samples, place, err := v.lead(ctx, math.Max(0, at-source.Offset)+tolerance)
	if err != nil {
		return nil, err
	}
	var frame *DecodedFrame
	if samples != nil {
		err = v.decode(ctx, []*group{{samples: samples, wanted: map[int]bool{place: true}}}, s, func(p *codec.Picture, at float64) {
			native := source.Native
			if crop != nil {
				px := CropPixels(native, *crop)
				native = [2]int{px[2], px[3]}
				W, H := float64(source.Native[0]), float64(source.Native[1])
				crop = &[4]float64{float64(px[0]) / W, float64(px[1]) / H, float64(px[2]) / W, float64(px[3]) / H}
			}
			frame = &DecodedFrame{Native: native, Frame: Frame{At: math.Max(0, at+source.Offset), Width: size[0], Height: size[1],
				RGB: picture.Render(p, picture.View{Crop: crop, Turn: v.track.Turn, Width: size[0], Height: size[1]})}}
		})
		if err != nil && (frame == nil || ctx.Err() != nil) {
			return nil, err
		}
	}
	if frame == nil {
		return nil, rustle.Fail("No frame exists at that time.", "NO_FRAME", "Pass a time inside the video.")
	}
	return frame, nil
}

// budget is the memory the pictures of all decoders of one call may take. A decoder holds
// about eight: what later pictures refer to, and what waits for its turn to be shown.
const budget = 240 << 20

// decode decodes the groups, several at a time, and hands over each wanted picture with its
// time, from several goroutines. It goes on past damage, and returns the first error.
func (v *video) decode(ctx context.Context, groups []*group, s *rustle.Settings, show func(p *codec.Picture, at float64)) error {
	// The longest first, so that none is left running alone at the end.
	groups = slices.Clone(groups)
	slices.SortStableFunc(groups, func(a, b *group) int { return len(b.samples) - len(a.samples) })
	// Half as much again as the samples, for the motion kept with them.
	pictures := budget / max(1, v.track.Width*v.track.Height*2)
	workers, threads, most := s.Workers, 1, 3
	if v.track.Codec == "av1" {
		// Its encoders really keep eight, in 16 bits a sample, so fewer groups at a time.
		pictures, most = pictures*4/7, 5
	}
	if d, err := videoDecoders[v.track.Codec](v.track.Config); err == nil {
		if _, ok := d.(codec.Threaded); ok {
			// Several pictures of a group at once keep the processor as busy as more groups
			// would, in much less memory. Groups of a few samples have no such pictures.
			samples := 0
			for _, g := range groups {
				samples += len(g.samples)
			}
			threads = min(max(1, samples/max(1, len(groups))/4), most)
			workers = (s.Workers + threads - 1) / threads
			workers = max(1, min(len(groups), workers, pictures/(8+threads)))
			threads = max(threads, min(s.Workers/workers, pictures/workers-8, 8))
		}
	}
	workers = max(1, min(len(groups), workers, max(2, pictures/8)))
	work := make(chan *group, len(groups))
	for _, g := range groups {
		work <- g
	}
	close(work)
	errs := make([]error, workers)
	var wait sync.WaitGroup
	for i := range workers {
		wait.Go(func() {
			var decoder codec.Video
			for g := range work {
				_, err := rustle.Use(Decoders(s), ctx, func() (struct{}, error) {
					if decoder == nil {
						d, err := videoDecoders[v.track.Codec](v.track.Config)
						if err != nil {
							return struct{}{}, err
						}
						if d, ok := d.(codec.Threaded); ok {
							d.Threads(threads)
						}
						decoder = d
					}
					return struct{}{}, v.run(ctx, decoder, g, show)
				})
				if err != nil && errs[i] == nil {
					errs[i] = err
				}
				if ctx.Err() != nil || (err != nil && errors.Is(err, codec.ErrUnsupported)) {
					return
				}
			}
		})
	}
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			return unreadable(ctx, err)
		}
	}
	return nil
}

// tint fills in the colors a stream leaves out from what its file says.
func tint(p *codec.Picture, c container.Colors) {
	const unsaid = 2
	if p.Matrix == unsaid && c.Matrix != 0 && c.Matrix != unsaid {
		p.Matrix, p.Full = c.Matrix, p.Full || c.Full
	}
	if p.Transfer == unsaid && c.Transfer != 0 {
		p.Transfer = c.Transfer
	}
	if p.Primaries == unsaid && c.Primaries != 0 {
		p.Primaries = c.Primaries
	}
}

// batch is how many samples are read at a time.
const batch = 128

func (v *video) run(ctx context.Context, decoder codec.Video, g *group, show func(p *codec.Picture, at float64)) (failed error) {
	defer codec.Rescue(&failed)
	left := len(g.wanted)
	take := func(pictures []*codec.Picture) {
		for _, p := range pictures {
			// Only wanted samples come back: the others are decoded with skip.
			if left > 0 && (g.wanted[int(p.PTS)] || p.Second > 0 && g.wanted[int(p.Second)]) {
				tint(p, v.track.Colors)
				show(p, g.samples[p.PTS].At)
				left--
			}
			if p.Release != nil {
				p.Release()
			}
		}
	}
	for from := 0; from < len(g.samples); from += batch {
		part := g.samples[from:min(len(g.samples), from+batch)]
		data, err := v.file.Load(ctx, v.track, part)
		if err != nil {
			return err
		}
		for i, sample := range data {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			place := from + i
			pictures, err := decoder.Decode(sample, int64(place), !g.wanted[place])
			if err != nil && failed == nil {
				failed = err
			}
			take(pictures)
			if errors.Is(err, codec.ErrUnsupported) {
				return err
			}
		}
	}
	take(decoder.Flush())
	return failed
}

// first decodes a track's first frame.
func first(ctx context.Context, f *container.File, t *container.Track) (*codec.Picture, float64, error) {
	if videoDecoders[t.Codec] == nil {
		return nil, 0, unsupported(t)
	}
	v := &video{f, t}
	samples, place, err := v.lead(ctx, 0)
	if err != nil {
		return nil, 0, err
	}
	var frame *codec.Picture
	var at float64
	if samples != nil {
		decoder, err := videoDecoders[t.Codec](t.Config)
		if err != nil {
			return nil, 0, unreadable(ctx, err)
		}
		err = v.run(ctx, decoder, &group{samples: samples, wanted: map[int]bool{place: true}}, func(p *codec.Picture, t float64) {
			frame, at = p, t
		})
		if err != nil && frame == nil {
			return nil, 0, unreadable(ctx, err)
		}
	}
	if frame == nil {
		return nil, 0, rustle.Fail("The video has no frame that can be decoded.", "DECODE_FAILED", "Check that the file plays in a media player, then retry.")
	}
	return frame, at, nil
}
