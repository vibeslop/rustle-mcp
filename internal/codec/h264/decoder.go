// Package h264 decodes H.264 video (ITU-T H.264), written from the specification.
package h264

import (
	"bytes"
	"fmt"
	"slices"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

type motion struct{ x, y int16 }

// picture is a frame being decoded or kept: its samples, and what later pictures and the
// deblocking filter need of its macroblocks.
type picture struct {
	y, u, v          []byte
	strideY, strideC int
	// deep are the planes instead, when bytes in 4:2:0 can't hold them.
	deep [3][]uint16
	// mv has 16 vectors a macroblock, ref 4 indices, and who 4 pictures, by their id.
	mv  [2][]motion
	ref [2][]int8
	who [2][]int32
	// intra is whether a macroblock is, and lined whether it is of one field.
	intra, lined []bool
	// apart is whether its fields are pictures of their own.
	apart bool

	id int32
	// pocs are the fields' places in display order, and poc the first of the two.
	pocs [2]int32
	poc  int32
	// pts is of the sample the first field came with, and second of the other's, if it is another.
	pts, second       int64
	frameNum, wrapped int
	// has are the fields it has so far; used those that later pictures may refer to, and long
	// the long-term ones of them.
	has, used, long uint8
	longIndex       int
	hidden          bool
	users           int // the reference list, the waiting line, the caller
	macroblocks     int
	shown           *sps
	codec.Progress
}

// decoder implements codec.Video.
type decoder struct {
	sequences [32]*sps
	pictures  [256]*pps
	// raw picture parameters are read again when their sequence changes.
	rawSPS [32][]byte
	rawPPS [256][]byte
	active *sps
	// fields is whether a sequence may have any.
	fields bool
	// lengths is the size of the length before each NAL unit; 0 is start codes.
	lengths int

	mu   sync.Mutex // guards free, size and users, since callers release from anywhere
	free []*picture
	form form
	deep codec.Buffers

	// current is the picture being read, which may still lack its second field.
	current *picture
	head    *slice // the first slice of the frame or field being read, nil between them
	field   *slice // the first field's first slice
	work    *work  // what to decode
	// flight is the pictures being decoded, oldest first, threads at most; idle is what is
	// left of those that are done, to use again.
	threads int
	flight  []*work
	idle    []*work
	failed  error
	refs    []*picture
	waiting []*picture
	ready   []*picture

	pocMSB, pocLSB, frameOffset int
	// lastFrameNum is the last reference's, lastNumber any picture's.
	lastFrameNum, lastNumber int
	nextID                   int32
	lastPOC                  int32 // of those shown
	odd                      bool  // some are odd: most streams count by twos
	hidden                   bool
	// crooked is that an encoder predicted lossless blocks of 8x8 from samples it hadn't smoothed.
	crooked bool
	pts     int64
	broken  bool // no keyframe seen yet
}

// form is what planes must agree in to be used again.
type form struct {
	wide, high int // in macroblocks
	chroma     int
	depths     [2]int
	fields     bool
}

// work is the decoding of one picture.
type work struct {
	*macroblocks
	full    rebuilder // instead, for what those can't
	picture *picture
	slices  []*slice
	part    uint8    // the first field, or the whole frame
	turn    int      // the first slice of the second field, -1 without one
	data    [][]byte // of each slice
	last    *picture // to fill in for what never came
	held    []*picture
	err     error
	done    chan struct{}
}

var (
	errPartition  = fmt.Errorf("H.264 data partitions: %w", codec.ErrUnsupported)
	errNoKeyframe = damaged("a picture before any keyframe")
)

// New makes a decoder. config is an MP4's avcC record, or nil for a stream with start
// codes and its parameters in it.
func New(config []byte) (codec.Video, error) {
	d := &decoder{broken: true, threads: 1}
	if len(config) == 0 {
		return d, nil
	}
	if len(config) < 7 || config[0] != 1 {
		return nil, damaged("avcC")
	}
	d.lengths = int(config[4]&3) + 1
	at := 6
	for pass, count := range [2]int{int(config[5] & 31), -1} {
		if pass == 1 {
			if at >= len(config) {
				break
			}
			count = int(config[at])
			at++
		}
		for range count {
			if at+2 > len(config) {
				return nil, damaged("avcC")
			}
			size := int(config[at])<<8 | int(config[at+1])
			at += 2
			if at+size > len(config) || size == 0 {
				return nil, damaged("avcC")
			}
			if err := d.parameters(config[at : at+size]); err != nil {
				return nil, err
			}
			at += size
		}
	}
	return d, nil
}

// parameters takes a sequence or picture parameter set.
func (d *decoder) parameters(nal []byte) error {
	rbsp := bitstream.Unescape(nil, nal[1:])
	if nal[0]&31 == 7 {
		id, s, err := readSPS(rbsp)
		if err != nil {
			return err
		}
		if d.sequences[id] != nil && bytes.Equal(d.rawSPS[id], rbsp) {
			return nil
		}
		d.sequences[id], d.rawSPS[id] = s, rbsp
		d.fields = d.fields || s.fields
		for i, raw := range d.rawPPS {
			if raw != nil && (d.pictures[i] == nil || d.pictures[i].sps == id) {
				if _, p, err := readPPS(raw, &d.sequences); err == nil {
					d.pictures[i] = p
				}
			}
		}
		return nil
	}
	if id := (&bitstream.Reader{Data: rbsp}).UE(); id < 256 {
		d.rawPPS[id] = rbsp
	}
	id, p, err := readPPS(rbsp, &d.sequences)
	if err != nil {
		return err
	}
	d.pictures[id] = p
	return nil
}

func (d *decoder) Decode(sample []byte, pts int64, skip bool) ([]*codec.Picture, error) {
	d.pts, d.hidden = pts, skip
	bitstream.Each(sample, d.lengths, func(nal []byte) { d.fail(d.unit(nal)) })
	d.close()
	if d.current != nil && d.current.has == wholeFrame {
		d.launch()
	}
	err := d.failed
	d.failed = nil
	return d.output(false), err
}

func (d *decoder) fail(err error) {
	if d.failed == nil {
		d.failed = err
	}
}

// Threads implements codec.Threaded. It is called before the first sample.
func (d *decoder) Threads(n int) { d.threads = max(1, n) }

func (d *decoder) unit(nal []byte) error {
	switch kind := nal[0] & 31; kind {
	case 7, 8:
		d.close()
		return d.parameters(nal)
	case 1, 5:
		refIDC := int(nal[0] >> 5 & 3)
		if d.hidden && refIDC == 0 && !d.fields {
			return nil
		}
		if d.work == nil {
			d.work = d.spare()
		}
		w := d.work
		n := len(w.slices)
		if n == len(w.data) {
			w.data = append(w.data, nil)
		}
		w.data[n] = bitstream.Unescape(w.data[n], nal[1:])
		r := newReader(w.data[n])
		s, err := d.header(r, refIDC, kind == 5)
		if err != nil || s == nil {
			return err
		}
		if d.head != nil && !d.same(s) {
			d.close()
		}
		if d.head == nil && d.current != nil && !d.completes(s) {
			w = d.spare()
			w.data = append(w.data[:0], d.work.data[n])
			d.work.data[n] = nil
			d.launch()
			d.work = w
		}
		if d.hidden && refIDC == 0 && !s.lined() && d.current == nil {
			return nil // the other field could be wanted, but this has no other
		}
		if d.current == nil {
			if err := d.begin(s); err != nil {
				return err
			}
		} else if d.head == nil {
			d.second(s)
		}
		if s.sps != d.head.sps {
			return errSlice
		}
		if err := d.reference(s, d.current); err != nil {
			return err
		}
		for l := range s.lists {
			for _, q := range s.lists[l][:s.counts[l]] {
				d.hold(q)
			}
		}
		s.data, s.crooked = r, d.crooked
		w.slices = append(w.slices, s)
		s.number = int32(len(w.slices))
		return nil
	case 2, 3, 4:
		return errPartition
	case 6:
		// x264 did until build 151, and players make up for it.
		if _, after, ok := bytes.Cut(nal, []byte("x264 - core ")); ok {
			build := 0
			for _, c := range after[:min(3, len(after))] {
				if c >= '0' && c <= '9' {
					build = build*10 + int(c-'0')
				}
			}
			d.crooked = build < 151
		}
	}
	return nil
}

// same is whether s belongs to the picture being decoded (7.4.1.2.4).
func (d *decoder) same(s *slice) bool {
	h := d.head
	return s.frameNum == h.frameNum && s.part == h.part && s.pps.sps == h.pps.sps && (s.refIDC == 0) == (h.refIDC == 0) && s.idr == h.idr &&
		s.idrID == h.idrID && s.pocLSB == h.pocLSB && s.deltaPOC == h.deltaPOC
}

// completes is whether s begins the second field of the picture being read (3.30).
func (d *decoder) completes(s *slice) bool {
	f := d.field
	return d.current.has == s.part^wholeFrame && s.lined() && s.frameNum == f.frameNum && s.sps == f.sps &&
		(f.refIDC != 0 || s.refIDC == 0) && (f.idr || !s.idr)
}

// begin starts a picture.
func (d *decoder) begin(s *slice) error {
	if s.sps != d.active {
		if form := (form{s.mbWidth, s.mbHeight, s.chroma, s.depths, s.fields}); d.form != form {
			d.forget()
			d.mu.Lock()
			d.free, d.form = nil, form
			d.mu.Unlock()
		}
		d.active = s.sps
	}
	if s.idr {
		d.forget()
		d.broken = false
	} else if d.broken && s.kind == sliceI {
		d.broken = false // a recovery point: from here pictures can be decoded
	} else if d.broken && len(d.refs) == 0 {
		return errNoKeyframe
	}
	if !s.idr && s.frameNum != d.lastFrameNum && s.frameNum != (d.lastFrameNum+1)&(1<<s.frameNumBits-1) && len(d.refs) > 0 {
		d.gap(s)
	}
	p := d.take(s.sps)
	p.pocs, p.pts, p.second, p.frameNum, p.hidden, p.has = d.order(s), d.pts, d.pts, s.frameNum, d.hidden, s.part
	p.poc, p.apart = place(p.pocs, s.part), s.lined()
	d.current, d.head, d.field = p, s, s
	w := d.work
	w.picture, w.last, w.part, w.turn = p, d.nearest(p, wholeFrame).picture, s.part, -1
	d.hold(p)
	d.hold(w.last)
	return nil
}

// second starts the second field of a picture.
func (d *decoder) second(s *slice) {
	p := d.current
	i := s.part - topField
	p.pocs[i] = d.order(s)[i]
	p.second = d.pts
	p.hidden = p.hidden && d.hidden
	p.has = wholeFrame
	d.work.turn = len(d.work.slices)
	d.head = s
}

// hold keeps a picture until the current work is done.
func (d *decoder) hold(p *picture) {
	if w := d.work; p != nil && !slices.Contains(w.held, p) {
		w.held = append(w.held, p)
		d.mu.Lock()
		p.users++
		d.mu.Unlock()
	}
}

// spare is work to fill in.
func (d *decoder) spare() *work {
	if n := len(d.idle); n > 0 {
		w := d.idle[n-1]
		d.idle = d.idle[:n-1]
		return w
	}
	return &work{}
}

// start decodes a picture that is all there, beside those before it if it may.
func (d *decoder) start(w *work) {
	w.err = nil
	f := d.form
	switch {
	case w.picture.shown.quick():
		if w.macroblocks == nil || w.wide != f.wide || w.high != f.high {
			w.macroblocks = newMacroblocks(f.wide, f.high)
		}
		w.full = nil
	case w.full == nil || !w.full.fits(f):
		w.full = newFull(f)
	}
	w.done = make(chan struct{})
	for len(d.flight) >= d.threads {
		d.land()
	}
	d.flight = append(d.flight, w)
	if d.threads == 1 {
		d.run(w)
		d.land()
		return
	}
	go d.run(w)
}

// land waits for the oldest picture being decoded.
func (d *decoder) land() {
	w := d.flight[0]
	d.flight = slices.Delete(d.flight, 0, 1)
	<-w.done
	d.fail(w.err)
	clear(w.slices)
	clear(w.held)
	w.slices, w.held = w.slices[:0], w.held[:0]
	w.picture, w.last = nil, nil
	d.idle = append(d.idle, w)
}

func (d *decoder) run(w *work) {
	defer func() {
		w.picture.Reach(codec.Whole)
		for _, q := range w.held {
			d.release(q)
		}
		close(w.done)
	}()
	defer codec.Rescue(&w.err)
	if w.full != nil {
		w.err = w.full.rebuild(w)
		return
	}
	w.begin(w.picture, w.slices)
	for _, s := range w.slices {
		if err := w.decode(s); err != nil && w.err == nil {
			w.err = err
		}
	}
	w.conceal(w.last)
	for w.smoothed < w.high {
		w.smoothRow()
	}
}

// gap stands in for reference pictures that are missing: left out by the encoder, which
// says so, or lost (8.2.5.2).
func (d *decoder) gap(s *slice) {
	span := 1 << s.frameNumBits
	missing := (s.frameNum - d.lastFrameNum - 1) & (span - 1)
	number := d.lastFrameNum
	if missing > s.refFrames {
		number = s.frameNum - s.refFrames - 1
	}
	for range min(missing, s.refFrames) {
		number = (number + 1) & (span - 1)
		// It holds what the picture before it shows.
		var last *picture
		for _, p := range d.refs {
			if last == nil || p.id > last.id {
				last = p
			}
		}
		if last == nil {
			return
		}
		last.Await(codec.Whole)
		p := d.take(s.sps)
		p.Reach(codec.Whole)
		copy(p.y, last.y)
		copy(p.u, last.u)
		copy(p.v, last.v)
		for i := range p.deep {
			copy(p.deep[i], last.deep[i])
		}
		for l := range 2 {
			clear(p.mv[l])
			fillWith(p.ref[l], -1)
			fillWith(p.who[l], -1)
		}
		fillWith(p.intra, true)
		clear(p.lined)
		p.pocs, p.poc, p.frameNum, p.has, p.used = last.pocs, last.poc, number, wholeFrame, wholeFrame
		d.slide(s)
		d.refs = append(d.refs, p)
	}
	d.lastFrameNum = number
}

func fillWith[T any](s []T, v T) {
	for i := range s {
		s[i] = v
	}
}

// slide makes room for a reference picture by dropping the oldest (8.2.5.3).
func (d *decoder) slide(s *slice) {
	for len(d.refs) >= max(1, s.refFrames) {
		oldest := -1
		for i, p := range d.refs {
			if p.used&^p.long == 0 {
				continue
			}
			wrapped := func(p *picture) int {
				if p.frameNum > s.frameNum {
					return p.frameNum - 1<<s.frameNumBits
				}
				return p.frameNum
			}
			if oldest < 0 || wrapped(p) < wrapped(d.refs[oldest]) {
				oldest = i
			}
		}
		if oldest < 0 {
			oldest = 0
		}
		d.drop(oldest)
	}
}

func (d *decoder) drop(i int) {
	d.refs[i].used, d.refs[i].long = 0, 0
	d.release(d.refs[i])
	d.refs = slices.Delete(d.refs, i, i+1)
}

// close ends the frame or field being read, which finds its place among the references.
func (d *decoder) close() {
	p, s := d.current, d.head
	if s == nil {
		return
	}
	d.head = nil
	reset := false
	if s.refIDC != 0 {
		reset = d.mark(s, p)
	}
	d.lastNumber = s.frameNum
	if s.refIDC != 0 {
		d.lastFrameNum = s.frameNum
	}
	if reset {
		// The picture counts as a keyframe from here on (memory_management 5).
		d.flushWaiting()
		first := place(p.pocs, s.part)
		p.pocs[0] -= first
		p.pocs[1] -= first
		p.frameNum = 0
		d.pocMSB, d.pocLSB, d.frameOffset = 0, 0, 0
		if s.part != bottomField {
			d.pocLSB = int(p.pocs[0])
		}
		d.lastFrameNum, d.lastNumber = 0, 0
	}
	p.poc = place(p.pocs, p.has)
	d.odd = d.odd || p.poc&1 != 0
}

// launch has the current picture decoded, and puts it in the waiting line.
func (d *decoder) launch() {
	p, w := d.current, d.work
	d.current, d.work, d.field = nil, nil, nil
	d.start(w)
	if p.hidden {
		d.release(p)
	} else {
		d.waiting = append(d.waiting, p)
	}
	for len(d.waiting) > d.active.reorder || d.active.steady && len(d.waiting) > 0 && d.waiting[d.first()].poc <= d.lastPOC+2-int32(one(d.odd)) {
		d.show()
	}
}

// first is which of the waiting pictures comes first.
func (d *decoder) first() int {
	first := 0
	for i, p := range d.waiting {
		if p.poc < d.waiting[first].poc {
			first = i
		}
	}
	return first
}

// show moves the waiting picture that comes first to those that are ready.
func (d *decoder) show() {
	first := d.first()
	d.ready = append(d.ready, d.waiting[first])
	d.lastPOC = d.waiting[first].poc
	d.waiting = slices.Delete(d.waiting, first, first+1)
}

func (d *decoder) flushWaiting() {
	for len(d.waiting) > 0 {
		d.show()
	}
	d.lastPOC = 0
}

// mark decides which pictures stay as references (8.2.5), the one or field just read among
// them. It reports whether a command made that like a keyframe.
func (d *decoder) mark(s *slice, p *picture) (reset bool) {
	keep := func() {
		p.used |= s.part
		if !slices.Contains(d.refs, p) {
			d.mu.Lock()
			p.users++
			d.mu.Unlock()
			d.refs = append(d.refs, p)
		}
	}
	if s.idr {
		if s.longTerm {
			p.long, p.longIndex = p.long|s.part, 0
		}
		keep()
		return false
	}
	// A second field goes where the first is.
	room := func() {
		if !slices.Contains(d.refs, p) {
			d.slide(s)
		}
	}
	if !s.adaptive {
		room()
		keep()
		return false
	}
	// forget drops parts of the pictures that match.
	forget := func(part uint8, match func(*picture) bool) {
		for i := len(d.refs) - 1; i >= 0; i-- {
			if q := d.refs[i]; match(q) {
				if q.used &^= part; q.used == 0 {
					d.drop(i)
				} else {
					q.long &^= part
				}
			}
		}
	}
	// split is the frame a picture's or field's number is of, and which part.
	split := func(number int) (int, uint8) {
		if !s.lined() {
			return number, wholeFrame
		}
		if number&1 == 0 {
			return number >> 1, s.part ^ wholeFrame
		}
		return number >> 1, s.part
	}
	short := func(difference int) (func(*picture) bool, uint8) {
		number := s.frameNum
		if s.lined() {
			number = 2*number + 1
		}
		number, part := split(number - difference - 1)
		number &= 1<<s.frameNumBits - 1
		return func(q *picture) bool { return q.used&^q.long&part != 0 && q.frameNum == number }, part
	}
	for _, c := range s.marking {
		switch c.op {
		case 1:
			match, part := short(c.a)
			forget(part, match)
		case 2:
			index, part := split(c.a)
			forget(part, func(q *picture) bool { return q.long&part != 0 && q.longIndex == index })
		case 3:
			match, part := short(c.a)
			forget(wholeFrame, func(q *picture) bool { return q.long != 0 && q.longIndex == c.b && !(s.lined() && match(q)) })
			for _, q := range d.refs {
				if match(q) {
					q.long, q.longIndex = q.long|part, c.b
				}
			}
		case 4:
			for _, part := range [2]uint8{topField, bottomField} {
				forget(part, func(q *picture) bool { return q.long&part != 0 && q.longIndex >= c.a })
			}
		case 5:
			forget(wholeFrame, func(*picture) bool { return true })
			p.long = 0
			reset = true
		case 6:
			forget(wholeFrame, func(q *picture) bool { return q != p && q.long != 0 && q.longIndex == c.a })
			p.long, p.longIndex = p.long|s.part, c.a
		}
	}
	room()
	keep()
	return reset
}

// forget drops every reference, and lets the pictures still waiting be shown.
func (d *decoder) forget() {
	d.flushWaiting()
	for len(d.refs) > 0 {
		d.drop(len(d.refs) - 1)
	}
}

// output hands over the pictures that are ready.
func (d *decoder) output(all bool) []*codec.Picture {
	if all {
		d.flushWaiting()
	}
	var out []*codec.Picture
	n := 0
	for _, p := range d.ready {
		if all {
			p.Await(codec.Whole)
		} else if !p.Has(codec.Whole) {
			break
		}
		n++
		out = append(out, d.shown(p))
	}
	d.ready = slices.Delete(d.ready, 0, n)
	return out
}

// shown is a picture as callers get it.
func (d *decoder) shown(p *picture) (out *codec.Picture) {
	s := p.shown
	lined := s.fields && slices.Contains(p.lined, true) // before it is used again
	x, y := s.left, s.top
	width, height := s.mbWidth*16-s.left-s.right, s.mbHeight*16-s.top-s.bottom
	if p.deep[0] != nil {
		f := &codec.Deep{Width: width, Height: height, Strides: [3]int{p.strideY, p.strideC, p.strideC},
			SubX: one(s.chroma < 3), SubY: one(s.chroma < 2), Depth: [3]int{s.depths[0], s.depths[1], s.depths[1]}, Lined: lined}
		f.Planes[0] = p.deep[0][y*p.strideY+x:]
		if s.chroma != 0 {
			for k := 1; k < 3; k++ {
				f.Planes[k] = p.deep[k][y>>f.SubY*p.strideC+x>>f.SubX:]
			}
		}
		out = d.deep.Picture(f)
		d.release(p)
	} else {
		out = &codec.Picture{
			Y: p.y[y*p.strideY+x:], U: p.u[y/2*p.strideC+x/2:], V: p.v[y/2*p.strideC+x/2:],
			StrideY: p.strideY, StrideC: p.strideC, Width: width, Height: height,
			Release: sync.OnceFunc(func() { d.release(p) }),
		}
	}
	out.PTS, out.Interlaced, out.Aspect = p.pts, lined, s.aspect
	if p.second != p.pts {
		out.Second = p.second
	}
	out.Matrix, out.Transfer, out.Primaries, out.Full = s.matrix, s.transfer, s.primaries, s.full
	return out
}

func (d *decoder) Flush() []*codec.Picture {
	d.close()
	if d.current != nil {
		d.launch()
	}
	for len(d.flight) > 0 {
		d.land()
	}
	out := d.output(true)
	d.forget()
	d.broken = true
	d.lastFrameNum, d.lastNumber, d.pocMSB, d.pocLSB, d.frameOffset = 0, 0, 0, 0, 0
	return out
}

// take is an unused picture, with one user.
func (d *decoder) take(s *sps) *picture {
	d.mu.Lock()
	defer d.mu.Unlock()
	var p *picture
	if n := len(d.free); n > 0 {
		p, d.free = d.free[n-1], d.free[:n-1]
	} else {
		w, h := s.mbWidth*16, s.mbHeight*16
		p = &picture{strideY: w, strideC: w / 2, macroblocks: s.mbWidth * s.mbHeight}
		if s.chroma == 1 && s.depths == [2]int{8, 8} {
			p.y, p.u, p.v = make([]byte, w*h), make([]byte, w*h/4), make([]byte, w*h/4)
		} else {
			size := [4]int{0, w * h / 4, w * h / 2, w * h}[s.chroma]
			if s.chroma == 3 {
				p.strideC = w
			}
			p.deep = [3][]uint16{make([]uint16, w*h), make([]uint16, size), make([]uint16, size)}
		}
		if s.fields {
			p.lined = make([]bool, p.macroblocks)
		}
		for l := range 2 {
			p.mv[l], p.ref[l], p.who[l] = make([]motion, 16*p.macroblocks), make([]int8, 4*p.macroblocks), make([]int32, 4*p.macroblocks)
		}
		p.intra = make([]bool, p.macroblocks)
	}
	p.Reset()
	d.nextID++
	p.id, p.shown, p.users, p.hidden = d.nextID, s, 1, false
	p.has, p.used, p.long = 0, 0, 0
	p.apart = false
	return p
}

func (d *decoder) release(p *picture) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f := p.shown
	if p.users--; p.users == 0 && d.form == (form{f.mbWidth, f.mbHeight, f.chroma, f.depths, f.fields}) {
		d.free = append(d.free, p)
	}
}
