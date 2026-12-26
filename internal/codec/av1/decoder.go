// Package av1 decodes AV1 video, written from its specification (version 1.0.0 with errata
// 1): every profile, at 8 to 12 bits, with film grain.
package av1

import (
	"fmt"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// raster is the samples of a frame, 16 bits each whatever their depth.
type raster struct {
	planes  [3][]uint16
	strides [3]int
}

// frame is a frame being decoded or kept for others to refer to.
type frame struct {
	raster
	layout
	lasting
	seq                     *sequence
	upscaled, width, height int
	miRows, miCols          int
	kind                    int
	orderHint               int
	hints                   [8]int
	grain                   grain
	motion                  []kept
	segments                []uint8
	cdfs                    cdfs
	users                   int // counted by the decoder's own goroutine only
	// parsed is closed when all but the samples is as it stays, done when they are too.
	parsed, done chan struct{}
}

// kept is what a frame remembers of how each of its 8x8 squares moved.
type kept struct {
	mv  vector
	ref int8
}

// decoder implements codec.Video. It reads headers; a job for each frame does the rest.
type decoder struct {
	seq               *sequence
	slots             [8]*frame
	hints             [8]int // when the frame of each slot is shown
	temporal, spatial int    // the layer of the frame being read

	job     *job   // the frame being collected
	flight  []*job // those being decoded, oldest first, threads at most
	idle    []*job
	threads int
	failed  error
	queue   []*output

	free     []*frame
	rasters  rasters
	pictures codec.Buffers
	shown    func(*frame) // for tests
}

// output is a picture to return once it is ready.
type output struct {
	f       *frame
	pts     int64
	picture *codec.Picture
	ready   chan struct{}
}

// New makes a decoder. The config is the contents of an MP4 file's av1C box, or nothing.
func New(config []byte) (codec.Video, error) {
	d := &decoder{threads: 1}
	if len(config) > 4 {
		if _, err := d.Decode(config[4:], 0, true); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Threads lets the decoder work on n frames at once.
func (d *decoder) Threads(n int) { d.threads = max(1, n) }

func (d *decoder) Decode(sample []byte, pts int64, skip bool) ([]*codec.Picture, error) {
	var failed error
	var last *frame
	finish := func() {
		if last == nil {
			return
		}
		if skip {
			d.release(last)
		} else {
			d.promise(last, pts)
		}
		last = nil
	}
	for len(sample) > 0 {
		b := bitstream.Reader{Data: sample}
		b.U(1)
		kind, extended, sized := int(b.U(4)), b.Flag(), b.Flag()
		b.U(1)
		d.temporal, d.spatial = 0, 0
		if extended {
			d.temporal, d.spatial = int(b.U(3)), int(b.U(2))
			b.U(3)
		}
		size := len(sample) - b.At/8
		if sized {
			size = 0
			for i := range 8 {
				v := int(b.U(8))
				size |= v & 127 << (7 * i)
				if v < 128 {
					break
				}
			}
		}
		from := b.At / 8
		if b.Over() || size > len(sample)-from {
			failed = damaged("unit longer than its sample")
			break
		}
		data := sample[from : from+size]
		sample = sample[from+size:]
		if d.seq != nil && kind > 2 && extended {
			// The first operating point has every layer.
			if p := d.seq.points[0]; p != 0 && (p>>d.temporal&1 == 0 || p>>(d.spatial+8)&1 == 0) {
				continue
			}
		}
		shown, err := d.unit(kind, data, skip)
		if err != nil {
			d.job = nil
			if failed == nil {
				failed = err
			}
		}
		if shown == nil {
			continue
		}
		if last != nil && d.seq.points[0]>>9 != 0 {
			d.release(last) // a lower layer of the same picture
			last = nil
		}
		finish()
		last = shown
	}
	finish()
	out, err := d.collect(d.threads - 1)
	if failed == nil {
		failed = err
	}
	return out, failed
}

// unit takes an OBU, and returns the frame it completes if that is to be shown, with a user
// for the caller.
func (d *decoder) unit(kind int, data []byte, unseen bool) (shown *frame, err error) {
	defer codec.Rescue(&err)
	const (
		sequenceUnit  = 1
		delimiterUnit = 2
		headerUnit    = 3
		tilesUnit     = 4
		frameUnit     = 6
		repeatedUnit  = 7
	)
	switch kind {
	case sequenceUnit:
		s, err := readSequence(&bitstream.Reader{Data: data})
		if err != nil {
			return nil, err
		}
		d.seq = s
	case delimiterUnit:
		d.job = nil
	case headerUnit, repeatedUnit, frameUnit:
		if d.job != nil && kind != frameUnit {
			return nil, nil // the same header again
		}
		if d.seq == nil {
			return nil, damaged("frame before the sequence header")
		}
		b := bitstream.Reader{Data: data}
		h, err := d.header(&b)
		if err != nil {
			return nil, err
		}
		if h.existing >= 0 {
			return d.show(h.existing)
		}
		if err := d.begin(h, unseen); err != nil {
			return nil, err
		}
		if kind == frameUnit {
			return d.group(data[(b.At+7)/8:], unseen)
		}
	case tilesUnit:
		if d.job != nil {
			return d.group(data, unseen)
		}
	}
	return nil, nil
}

// show returns a frame decoded earlier. Showing a keyframe starts the stream afresh from it.
func (d *decoder) show(slot int) (*frame, error) {
	f := d.slots[slot]
	if f == nil {
		return nil, damaged("a frame that was never decoded")
	}
	f.users++
	if f.kind == keyFrame {
		for i := range d.slots {
			d.put(i, f)
		}
	}
	return f, nil
}

func (d *decoder) put(slot int, f *frame) {
	f.users++
	d.drop(slot)
	d.slots[slot], d.hints[slot] = f, f.orderHint
}

func (d *decoder) drop(slot int) {
	d.release(d.slots[slot])
	d.slots[slot] = nil
}

func (d *decoder) release(f *frame) {
	if f == nil {
		return
	}
	if f.users--; f.users == 0 {
		d.rasters.put(f.raster)
		f.raster = raster{}
		d.free = append(d.free, f)
	}
}

// largest is the most samples of a frame: 8K, and a third more. A damaged header must not
// take all memory.
const largest = 8192 * 5760

// begin starts collecting a frame's tiles.
func (d *decoder) begin(h *header, unseen bool) error {
	if h.upscaled*h.height > largest {
		return fmt.Errorf("AV1 of %dx%d: %w", h.upscaled, h.height, codec.ErrUnsupported)
	}
	j := &job{}
	if n := len(d.idle); n > 0 {
		j, d.idle = d.idle[n-1], d.idle[:n-1]
	}
	j.seq, j.h, j.pool, j.have = d.seq, h, &d.rasters, 0
	j.parts = sized(j.parts, (len(h.colStarts)-1)*(len(h.rowStarts)-1))
	clear(j.parts)
	d.job = j
	return nil
}

// group takes tiles (5.11.1), and lets the frame be decoded when it has them all.
func (d *decoder) group(data []byte, unseen bool) (*frame, error) {
	j, h := d.job, d.job.h
	b := bitstream.Reader{Data: data}
	first, last := 0, len(j.parts)-1
	if last > 0 && b.Flag() {
		n := h.colsLog2 + h.rowsLog2
		first, last = int(b.U(n)), int(b.U(n))
	}
	at := (b.At + 7) / 8
	if at > len(data) || last < first || last >= len(j.parts) {
		return nil, damaged("tiles %d to %d of %d", first, last, len(j.parts))
	}
	data = data[at:]
	for i := first; i <= last; i++ {
		size := len(data)
		if i < last {
			if size < h.sizeBytes {
				return nil, damaged("tile sizes cut short")
			}
			size = 1
			for k, v := range data[:h.sizeBytes] {
				size += int(v) << (8 * k)
			}
			if data = data[h.sizeBytes:]; size > len(data) {
				return nil, damaged("tile longer than its unit")
			}
		}
		if j.parts[i] == nil {
			j.have++
		}
		j.parts[i], data = data[:size:size], data[size:]
	}
	if last < len(j.parts)-1 {
		return nil, nil
	}
	d.job = nil
	if j.have < len(j.parts) {
		return nil, damaged("missing tiles")
	}
	if unseen && h.refresh == 0 {
		d.idle = append(d.idle, j)
		return nil, nil // nobody asks for it
	}
	return d.start(j), nil
}

// start sends a job on its way, and returns its frame if that is to be shown.
func (d *decoder) start(j *job) *frame {
	if err := d.land(d.threads - 1); err != nil && d.failed == nil {
		d.failed = err // a sample may hold several frames
	}
	h, s := j.h, j.seq
	f := &frame{}
	if n := len(d.free); n > 0 {
		f, d.free = d.free[n-1], d.free[:n-1]
	}
	*f = frame{
		layout: s.layout, lasting: h.lasting, seq: s,
		upscaled: h.upscaled, width: h.width, height: h.height, miRows: h.miRows, miCols: h.miCols,
		kind: h.kind, orderHint: h.orderHint, hints: h.hints, grain: h.grain,
		motion: f.motion, segments: f.segments, users: 1,
		parsed: make(chan struct{}), done: make(chan struct{}),
	}
	j.cur = f
	f.users++
	if !h.intra {
		for i, slot := range h.refs {
			j.from[lastFrame+i] = d.slots[slot]
			d.slots[slot].users++
		}
	}
	for i := range d.slots {
		if h.refresh>>i&1 == 1 {
			d.put(i, f)
		}
	}
	d.flight = append(d.flight, j)
	if d.threads > 1 {
		go j.run()
	} else {
		j.run()
	}
	if h.show {
		return f
	}
	d.release(f)
	return nil
}

// land waits for the oldest frames until at most n are being decoded.
func (d *decoder) land(n int) (failed error) {
	for len(d.flight) > n {
		j := d.flight[0]
		<-j.cur.done
		if j.err != nil && failed == nil {
			failed = j.err
		}
		for i, f := range j.from {
			d.release(f)
			j.from[i] = nil
		}
		d.release(j.cur)
		j.cur, j.err = nil, nil
		d.idle = append(d.idle, j)
		d.flight = append(d.flight[:0], d.flight[1:]...)
	}
	return failed
}

// promise readies a picture to be returned, which takes over the caller's use of the frame.
func (d *decoder) promise(f *frame, pts int64) {
	o := &output{f: f, pts: pts, ready: make(chan struct{})}
	d.queue = append(d.queue, o)
	work := func() {
		defer close(o.ready)
		<-f.done
		if d.shown == nil {
			o.picture = d.convert(f, pts)
		}
	}
	if d.threads > 1 {
		go work()
	} else {
		work()
	}
}

// collect returns the pictures that are ready, once at most n frames are being decoded.
func (d *decoder) collect(n int) (out []*codec.Picture, failed error) {
	if failed = d.land(n); failed == nil {
		failed = d.failed
	}
	d.failed = nil
	for len(d.queue) > 0 {
		o := d.queue[0]
		if len(d.queue) <= n {
			select {
			case <-o.ready:
			default:
				return out, failed
			}
		}
		<-o.ready
		if d.shown != nil {
			d.shown(o.f)
		} else {
			out = append(out, o.picture)
		}
		d.release(o.f)
		d.queue = append(d.queue[:0], d.queue[1:]...)
	}
	return out, failed
}

// convert makes a picture in 8 bits and 4:2:0, with the grain that was taken off it.
func (d *decoder) convert(f *frame, pts int64) *codec.Picture {
	from := &f.raster
	if f.grain.on && f.seq.filmGrain {
		grained := d.rasters.get(f.upscaled, f.height, &f.layout)
		defer d.rasters.put(grained)
		f.roughen(&grained)
		from = &grained
	}
	out := d.pictures.Picture(&codec.Deep{
		Planes: from.planes, Strides: from.strides, Width: f.upscaled, Height: f.height,
		SubX: f.subX, SubY: f.subY, Depth: [3]int{f.depth, f.depth, f.depth},
	})
	s := f.seq
	out.PTS, out.Full = pts, s.full
	out.Matrix, out.Transfer, out.Primaries = s.matrix, s.transfer, s.primaries
	return out
}

func (d *decoder) Flush() []*codec.Picture {
	out, _ := d.collect(0)
	for i := range d.slots {
		d.drop(i)
	}
	d.job = nil
	return out
}
