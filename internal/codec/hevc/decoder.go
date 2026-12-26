// Package hevc decodes HEVC video (ITU-T H.265), written from the specification: the main
// profiles at 8 to 12 bits, in 4:0:0 to 4:4:4.
package hevc

import (
	"slices"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

// picture is a frame being decoded or kept. Samples have 16 bits whatever their depth.
type picture struct {
	planes  [3][]uint16
	strides [3]int
	// kept is the motion of each 16x16 block, for later pictures.
	kept       []keptMotion
	keptAcross int

	poc    int32
	pts    int64
	slot   int8 // its number while the current picture is read
	long   bool
	hidden bool
	users  int // the reference list, the waiting line
	shown  *sps
	codec.Progress

	// out is the picture as callers get it, once turned says so.
	out    *codec.Picture
	turned codec.Progress
}

// decoder implements codec.Video.
type decoder struct {
	sequences [16]*sps
	pictures  [64]*pps
	// Parameters as they came: repeated ones, which are common, must not cost anything, and
	// a picture's are read again when its sequence's change.
	rawSPS  [16][]byte
	raw     [64][]byte
	active  *sps
	lengths int

	mu   sync.Mutex // guards active's change, free and users: pictures are let go from anywhere
	free []*picture

	current *picture
	last    *slice // the current picture's last one
	work    *work  // and what to decode of it
	// flight is the pictures being decoded, oldest first, threads at most; idle is what is
	// left of those that are done, to use again.
	threads int
	flight  []*work
	idle    []*work
	failed  error
	refs    []*picture
	waiting []*picture
	ready   []*picture

	pocBase int32 // the last reference of the lowest layer's
	broken  bool  // decoding starts at the next picture where it can
	leading bool  // pictures shown before the one it started at can't be decoded
	hidden  bool
	pts     int64
	buffers codec.Buffers
}

// work is the decoding of one picture.
type work struct {
	*coder
	picture *picture
	slices  []*slice
	data    [][]byte // of each slice
	near    *picture // to fill in for what never came
	held    []*picture
	err     error
	done    chan struct{}
}

// New makes a decoder. config is an MP4's hvcC record, or nil for a stream with start codes
// and its parameters in it.
func New(config []byte) (codec.Video, error) {
	d := &decoder{broken: true, threads: 1}
	if len(config) == 0 {
		return d, nil
	}
	if len(config) < 23 {
		return nil, damaged("hvcC")
	}
	d.lengths = int(config[21]&3) + 1
	at := 23
	for range config[22] {
		if at+3 > len(config) {
			return nil, damaged("hvcC")
		}
		count := int(config[at+1])<<8 | int(config[at+2])
		at += 3
		for range count {
			if at+2 > len(config) {
				return nil, damaged("hvcC")
			}
			size := int(config[at])<<8 | int(config[at+1])
			at += 2
			if at+size > len(config) {
				return nil, damaged("hvcC")
			}
			if nal := config[at : at+size]; size > 2 && nal[0]>>1 >= 33 && nal[0]>>1 <= 34 {
				if err := d.parameters(nal); err != nil {
					return nil, err
				}
			}
			at += size
		}
	}
	return d, nil
}

// parameters takes a sequence or picture parameter set.
func (d *decoder) parameters(nal []byte) error {
	rbsp := bitstream.Unescape(nil, nal[2:])
	if nal[0]>>1 == 33 {
		for i, raw := range d.rawSPS {
			if raw != nil && slices.Equal(raw, rbsp) && d.sequences[i] != nil {
				return nil
			}
		}
		id, s, err := readSPS(rbsp)
		if err != nil {
			return err
		}
		d.sequences[id], d.rawSPS[id] = s, rbsp
		for i, raw := range d.raw {
			if raw != nil && (d.pictures[i] == nil || d.pictures[i].sequence == id) {
				if _, p, err := readPPS(raw, &d.sequences); err == nil {
					d.pictures[i] = p
				}
			}
		}
		return nil
	}
	if id := (&bitstream.Reader{Data: rbsp}).UE(); id < 64 {
		if d.pictures[id] != nil && slices.Equal(d.raw[id], rbsp) {
			return nil
		}
		d.raw[id] = rbsp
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
	bitstream.Each(sample, d.lengths, func(nal []byte) {
		if len(nal) >= 3 {
			d.fail(d.take(nal))
		}
	})
	d.finish()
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

// take handles a NAL unit.
func (d *decoder) take(nal []byte) error {
	kind, layer := int(nal[0]>>1&63), int(nal[1]&7)-1
	if nal[0]&1 != 0 || nal[1]>>3 != 0 || layer < 0 {
		return nil // an enhancement for other decoders, such as a second view or an alpha mask
	}
	switch {
	case kind == 33 || kind == 34:
		d.finish()
		return d.parameters(nal)
	case kind == 36 || kind == 37: // the end of a sequence
		d.finish()
		d.broken = true
		return nil
	case kind > 21 || kind > 9 && kind < 16:
		return nil
	}
	first := nal[2]&0x80 != 0
	if first {
		d.finish()
	}
	// Pictures shown before the one decoding started at refer to others before it.
	if (kind == 8 || kind == 9) && (d.leading || d.broken) {
		return nil
	}
	// The even kinds below 16 are for pictures that none of the same layer refers to.
	if d.hidden && kind < 16 && kind&1 == 0 && d.active != nil && layer == d.active.layers-1 {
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
	w.data[n] = bitstream.Unescape(w.data[n], nal[2:])
	r := &bitstream.Reader{Data: w.data[n]}
	s, err := d.header(r, kind, layer)
	if err != nil {
		return err
	}
	if s.first {
		if err := d.begin(s); err != nil {
			return err
		}
	} else if d.current == nil || s.sps != d.active {
		return damaged("slice of a missing picture")
	}
	s.poc = d.current.poc
	if !s.dependent && s.kind != sliceI {
		if err := d.list(s); err != nil {
			return err
		}
	}
	d.last = s
	s.data, s.start = r.Data, r.At>>3
	w.slices = append(w.slices, s)
	return nil
}

// begin starts a picture.
func (d *decoder) begin(s *slice) error {
	restart := s.isRandom() && (d.broken || s.nal <= 20) // anything but a CRA further on
	if !restart && d.broken {
		return damaged("a picture before any keyframe")
	}
	if s.sps != d.active {
		if !restart {
			return damaged("parameters changed between keyframes")
		}
		d.forget()
		d.mu.Lock()
		d.active, d.free = s.sps, nil
		d.mu.Unlock()
	}
	// How many times the count's low bits have wrapped (8.3.1).
	poc := s.pocLSB
	if !restart {
		span := int32(1) << s.sps.pocBits
		low := d.pocBase & (span - 1)
		poc += d.pocBase - low
		if s.pocLSB < low && low-s.pocLSB >= span/2 {
			poc += span
		} else if s.pocLSB > low && s.pocLSB-low > span/2 {
			poc -= span
		}
	} else {
		d.forget()
		d.broken = false
	}
	if s.isRandom() {
		d.leading = restart
	}
	if s.layer == 0 && !(s.nal >= 6 && s.nal <= 9) && (s.nal >= 16 || s.nal&1 == 1) {
		d.pocBase = poc
	}
	s.poc = poc
	d.keepReferences(s)
	p := d.fresh(s.sps)
	p.poc, p.pts, p.hidden = poc, d.pts, d.hidden || s.hidden
	if s.sps.temporal {
		p.keptAcross = (s.sps.width + 15) / 16
		if n := p.keptAcross * ((s.sps.height + 15) / 16); len(p.kept) != n {
			p.kept = make([]keptMotion, n)
		}
	}
	d.current = p
	return nil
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
func (d *decoder) start(w *work, p *picture) {
	w.picture, w.err, w.near = p, nil, d.nearest(p.poc)
	if w.coder == nil || w.sps != d.active {
		w.coder = newCoder(d.active)
	}
	w.done = make(chan struct{})
	// Slices refer to nothing but these.
	w.held = append(append(w.held[:0], d.refs...), p)
	for _, q := range w.held {
		d.hold(q)
	}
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
	clear(w.heads)
	w.slices, w.held = w.slices[:0], w.held[:0]
	w.picture, w.near, w.p, w.s = nil, nil, nil, nil
	d.idle = append(d.idle, w)
}

func (d *decoder) run(w *work) {
	p := w.picture
	defer func() {
		p.Reach(codec.Whole)
		p.turned.Reach(1)
		for _, q := range w.held {
			d.release(q)
		}
		close(w.done)
	}()
	defer codec.Rescue(&w.err)
	w.begin(p)
	for _, s := range w.slices {
		if err := w.decode(s); err != nil && w.err == nil {
			w.err = err
		}
	}
	if w.decoded < len(w.address) {
		w.conceal(p, w.near)
	}
	w.finish()
	p.Reach(codec.Whole)
	if !p.hidden {
		p.out = d.convert(p)
	}
}

// find is the reference picture with a count, or whose count's low bits are poc.
func (d *decoder) find(poc int32, full bool, bits int) *picture {
	for _, p := range d.refs {
		if p.poc == poc || !full && p.poc&(1<<bits-1) == poc {
			return p
		}
	}
	return nil
}

// keepReferences drops the reference pictures that the slice no longer lists (8.3.2), and
// makes stand-ins for those that are missing.
func (d *decoder) keepReferences(s *slice) {
	var kept []*picture
	add := func(p *picture, long bool, poc int32, used bool) {
		if p == nil {
			if !used {
				return
			}
			p = d.standIn(poc)
		} else if !slices.Contains(kept, p) {
			d.hold(p)
		}
		p.long = long
		if !slices.Contains(kept, p) {
			kept = append(kept, p)
		}
	}
	for i := range s.long {
		l := &s.long[i]
		if l.full {
			l.poc += s.poc
		}
		add(d.find(l.poc, l.full, s.sps.pocBits), true, l.poc, l.used)
	}
	for i, delta := range s.short.delta {
		add(d.find(s.poc+delta, true, 0), false, s.poc+delta, s.short.used[i])
	}
	for _, p := range d.refs {
		d.release(p)
	}
	d.refs = kept
	for i, p := range d.refs {
		p.slot = int8(i)
	}
}

// standIn is a picture in place of one that is missing: a copy of the one nearest to it.
func (d *decoder) standIn(poc int32) *picture {
	p := d.fresh(d.active)
	p.poc, p.hidden = poc, true
	near := d.nearest(poc)
	if near != nil {
		near.Await(codec.Whole)
	}
	for i := range p.planes {
		if near != nil {
			copy(p.planes[i], near.planes[i])
			continue
		}
		for k := range p.planes[i] {
			p.planes[i][k] = 1 << (d.active.depth[i] - 1)
		}
	}
	p.kept = nil
	p.Reach(codec.Whole)
	return p
}

// nearest is the reference picture closest in time to a count.
func (d *decoder) nearest(poc int32) *picture {
	var near *picture
	for _, q := range d.refs {
		if near == nil || max(q.poc-poc, poc-q.poc) < max(near.poc-poc, poc-near.poc) {
			near = q
		}
	}
	return near
}

// list makes a slice's reference lists (8.3.4).
func (d *decoder) list(s *slice) error {
	var before, after, long []*picture
	for i, delta := range s.short.delta {
		if !s.short.used[i] {
			continue
		}
		p := d.find(s.poc+delta, true, 0)
		if delta < 0 {
			before = append(before, p)
		} else {
			after = append(after, p)
		}
	}
	for _, l := range s.long {
		poc := l.poc
		if l.full && !s.first {
			poc += s.poc // keepReferences has done the first slice's
		}
		if l.used {
			long = append(long, d.find(poc, l.full, s.sps.pocBits))
		}
	}
	s.forward = true
	for l := range 2 {
		all := slices.Concat(before, after, long)
		if l == 1 {
			all = slices.Concat(after, before, long)
		}
		for i := range s.active[l] {
			k := i
			if s.listed[l] != nil {
				k = s.listed[l][i]
			}
			p := all[k%len(all)]
			if p == nil {
				return damaged("slice's references")
			}
			s.refs[l][i], s.slot[l][i], s.lasting[l][i] = p, p.slot, p.long
			if p.poc > s.poc {
				s.forward = false
			}
		}
	}
	return nil
}

// finish has the current picture decoded, and gives it its place among the references and
// in the waiting line.
func (d *decoder) finish() {
	p := d.current
	if p == nil {
		return
	}
	w := d.work
	d.current, d.last, d.work = nil, nil, nil
	d.start(w, p)
	// Every picture may be referred to until the next one says which are not.
	d.hold(p)
	d.refs = append(d.refs, p)
	if p.hidden {
		d.release(p)
		return
	}
	d.waiting = append(d.waiting, p)
	for len(d.waiting) > d.active.reorder {
		d.show()
	}
}

// conceal fills the CTBs that never came with the nearest picture's.
func (c *coder) conceal(p, near *picture) {
	if near != nil {
		near.Await(codec.Whole)
	}
	for rs, address := range c.address {
		if address >= 0 {
			continue
		}
		size := 1 << c.logCTB
		x, y := rs%c.wide*size, rs/c.wide*size
		w, h := min(size, c.width-x), min(size, c.height-y)
		fill(c, c.motions, x, y, w, h, still)
		fill(c, c.info, x, y, w, h, isIntra)
		fill(c, c.edges, x, y, w, h, 0)
		c.saos[rs] = [3]saoParams{}
		for plane, samples := range p.planes {
			x, y, w, h := x, y, w, h
			if plane > 0 {
				x, y, w, h = x>>c.subX, y>>c.subY, w>>c.subX, h>>c.subY
			}
			if len(samples) == 0 {
				continue
			}
			for j := range h {
				at := (y+j)*p.strides[plane] + x
				row := samples[at:][:w]
				if near != nil {
					copy(row, near.planes[plane][at:])
					continue
				}
				for i := range row {
					row[i] = 1 << (c.depth[plane] - 1)
				}
			}
		}
	}
}

// show moves the waiting picture that comes first to those that are ready.
func (d *decoder) show() {
	first := 0
	for i, p := range d.waiting {
		if p.poc < d.waiting[first].poc {
			first = i
		}
	}
	d.ready = append(d.ready, d.waiting[first])
	d.waiting = slices.Delete(d.waiting, first, first+1)
}

// forget drops every reference, and lets the pictures still waiting be shown.
func (d *decoder) forget() {
	for len(d.waiting) > 0 {
		d.show()
	}
	for _, p := range d.refs {
		d.release(p)
	}
	d.refs = d.refs[:0]
}

// output hands over the pictures that are ready, and waits for them if it is to be all.
func (d *decoder) output(all bool) []*codec.Picture {
	var out []*codec.Picture
	n := 0
	for _, p := range d.ready {
		if all {
			p.turned.Await(1)
		} else if !p.turned.Has(1) {
			break
		}
		n++
		if p.out != nil {
			out = append(out, p.out)
			p.out = nil
		}
		d.release(p)
	}
	d.ready = slices.Delete(d.ready, 0, n)
	return out
}

// convert makes a picture in 8 bits and 4:2:0.
func (d *decoder) convert(p *picture) *codec.Picture {
	s := p.shown
	f := codec.Deep{
		Strides: p.strides, Width: s.width - s.left - s.right, Height: s.height - s.top - s.bottom,
		SubX: s.subX, SubY: s.subY, Depth: s.depth,
	}
	for plane, samples := range p.planes {
		if len(samples) == 0 {
			continue
		}
		x, y := s.left, s.top
		if plane > 0 {
			x, y = x>>s.subX, y>>s.subY
		}
		f.Planes[plane] = samples[y*p.strides[plane]+x:]
	}
	out := d.buffers.Picture(&f)
	out.PTS, out.Matrix, out.Transfer, out.Primaries, out.Full = p.pts, s.matrix, s.transfer, s.primaries, s.full
	return out
}

func (d *decoder) Flush() []*codec.Picture {
	d.finish()
	for len(d.flight) > 0 {
		d.land()
	}
	d.forget()
	out := d.output(true)
	d.broken = true
	return out
}

// fresh is an unused picture, with one user.
func (d *decoder) fresh(s *sps) *picture {
	d.mu.Lock()
	defer d.mu.Unlock()
	var p *picture
	if n := len(d.free); n > 0 {
		p, d.free = d.free[n-1], d.free[:n-1]
	} else {
		p = &picture{}
		for plane := range p.planes {
			w, h := s.width, s.height
			if plane > 0 {
				w, h = w>>s.subX, h>>s.subY
				if s.chroma == 0 {
					w, h = 0, 0
				}
			}
			p.planes[plane], p.strides[plane] = make([]uint16, w*h), w
		}
	}
	p.Reset()
	p.turned.Reset()
	p.shown, p.users, p.long, p.hidden = s, 1, false, false
	return p
}

func (d *decoder) hold(p *picture) {
	d.mu.Lock()
	p.users++
	d.mu.Unlock()
}

func (d *decoder) release(p *picture) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.users--; p.users == 0 && p.shown == d.active {
		d.free = append(d.free, p)
	}
}
