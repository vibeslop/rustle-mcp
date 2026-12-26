// Package mpeg4 decodes MPEG-4 Part 2 video (ISO/IEC 14496-2), as DivX, Xvid and older phones
// and cameras write it, and its simpler relatives H.263 and Flash's first codec.
package mpeg4

import (
	"bytes"
	"fmt"
	"math/bits"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

// The kinds of picture.
const (
	pictureI = iota
	pictureP
	pictureB
	pictureS // P with global motion
)

// dialect is which of the formats a stream is in.
type dialect uint8

const (
	full  dialect = iota
	short         // H.263, or MPEG-4's short video header
	flash         // Sorenson's
)

// layer is what holds for a stretch of video: the video object layer's header.
type layer struct {
	width, height int
	wide, high    int // in macroblocks
	ticks, bits   int // a second's, and how many bits their count takes
	aspect        [2]int
	lowDelay      bool
	interlaced    bool
	points        int // of global motion
	accuracy      int
	quantBits     int
	weighted      bool // MPEG's way of scaling coefficients, not H.263's
	weights       [2][64]uint8
	quarter       bool
	marked        bool // resync markers may turn up
	partitioned   bool
	reversible    bool
}

// header is a picture's.
type header struct {
	kind         int
	down         bool // vop_rounding_type
	limit        int  // from which QP on DC coefficients are coded like the others
	topFirst     bool
	alternate    bool
	qp           int
	reach        [2]int
	time         int
	since, whole int // the ticks from the frame before to this, and to the one after
	warp         warp
}

type vector struct{ x, y int16 }

// motion is what a B picture takes from the picture after it.
type motion struct {
	vectors [][4]vector
	still   []bool // macroblocks that weren't coded
	fields  []fieldMotion
}

type fieldMotion struct {
	on      bool
	vectors [2]vector
	from    [2]uint8
}

type decoder struct {
	dialect dialect
	layer   *layer
	pic     header
	pool    mpeg.Pool
	// before and after are the last two frames others refer to, in display order.
	before, after *mpeg.Frame
	current       *mpeg.Frame
	out           []*codec.Picture
	pts           int64
	skip          bool
	// kept is a second picture that came in one sample, as DivX packs them, for the next,
	// which then holds none.
	kept []byte

	second, lastSecond int // time bases
	last               int // the last referred frame's time
	gap                int // ticks between the last two
	tick               int // a frame's length, from the first B picture

	r     bitstream.Reader
	mbs   []macroblock
	from  int // the first macroblock of the packet
	block [64]int32
	pmv   [2][2]vector
}

func New(config []byte) (codec.Video, error) {
	d := &decoder{}
	if len(config) > 4 {
		if err := d.units(config); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// H263 makes a decoder of H.263, and Flash of the variant in old Flash videos.
func H263([]byte) (codec.Video, error)  { return &decoder{dialect: short}, nil }
func Flash([]byte) (codec.Video, error) { return &decoder{dialect: flash}, nil }

// Kind is the kind of picture a sample holds first, I, P, B or S, or 0 for none.
func Kind(sample []byte) byte {
	k := bytes.Index(sample, []byte{0, 0, 1, 0xb6})
	if k < 0 || k+4 >= len(sample) {
		if len(sample) > 0 && len(sample) < 8 {
			return 'B' // Stands for the second picture of the sample before.
		}
		return 0
	}
	kind := sample[k+4] >> 6
	if len(sample) < 9 && kind == pictureP {
		return 'B'
	}
	return "IPBS"[kind]
}

func (d *decoder) Decode(sample []byte, pts int64, skip bool) (_ []*codec.Picture, err error) {
	defer func() { d.out = nil }()
	d.pts, d.skip = pts, skip
	if d.dialect != full {
		err = d.picture(sample)
		return d.out, err
	}
	if len(d.kept) > 0 {
		kept := d.kept
		d.kept = nil
		if k := Kind(sample); k == 'B' && len(sample) < 20 || k == 0 {
			sample = kept
		} else if err = d.picture(kept); err != nil {
			return d.out, err
		}
	}
	err = d.units(sample)
	return d.out, err
}

// units goes through a sample's start codes.
func (d *decoder) units(sample []byte) error {
	next := func(at int) int {
		if k := bytes.Index(sample[at:], []byte{0, 0, 1}); k >= 0 {
			return at + k
		}
		return len(sample)
	}
	shown := false
	var failed error
	at := next(0)
	if at+4 > len(sample) && len(sample) > 3 && sample[0] == 0 && sample[1] == 0 && sample[2]&0xfc == 0x80 {
		d.dialect = short // MPEG-4's name on H.263
		return d.picture(sample)
	}
	for at+4 <= len(sample) {
		end := next(at + 4)
		code, body := sample[at+3], sample[at+4:end]
		var err error
		switch {
		case code >= 0x20 && code < 0x30:
			var l *layer
			if l, err = readLayer(body); err == nil {
				if d.layer != nil && (d.layer.width != l.width || d.layer.height != l.height) {
					d.empty()
				}
				d.layer = l
			}
		case code == 0xb3:
			r := bitstream.Reader{Data: body}
			hours, minutes := int(r.U(5)), int(r.U(6))
			r.U(1)
			d.second = hours*3600 + minutes*60 + int(r.U(6))
		case code == 0xb6 && shown:
			d.kept = bytes.Clone(body)
		case code == 0xb6:
			shown = true
			err = d.picture(body)
		}
		if err != nil && failed == nil {
			failed = err
		}
		at = end
	}
	return failed
}

func unsupported(what string) error {
	return fmt.Errorf("MPEG-4 video with %s: %w", what, codec.ErrUnsupported)
}

func readLayer(body []byte) (*layer, error) {
	r := &bitstream.Reader{Data: body}
	l := &layer{ticks: 25, quantBits: 5, aspect: [2]int{1, 1}, weights: usual}
	r.U(9)
	version := 1
	if r.Flag() {
		version = int(r.U(4))
		r.U(3)
	}
	if shape := int(r.U(4)); shape == 15 {
		l.aspect = [2]int{int(r.U(8)), int(r.U(8))}
	} else if shape >= 2 && shape <= 5 {
		l.aspect = [4][2]int{{12, 11}, {10, 11}, {16, 11}, {40, 33}}[shape-2]
	}
	if r.Flag() {
		r.U(2)
		l.lowDelay = r.Flag()
		if r.Flag() {
			r.U(32)
			r.U(32)
			r.U(15)
		}
	}
	if r.U(2) != 0 {
		return nil, unsupported("a shape of its own")
	}
	r.U(1)
	l.ticks = max(1, int(r.U(16)))
	l.bits = max(1, bits.Len(uint(l.ticks-1)))
	r.U(1)
	if r.Flag() {
		r.U(l.bits)
	}
	r.U(1)
	l.width = int(r.U(13))
	r.U(1)
	l.height = int(r.U(13))
	r.U(1)
	l.wide, l.high = (l.width+15)/16, (l.height+15)/16
	l.interlaced = r.Flag()
	if !r.Flag() {
		return nil, unsupported("overlapped motion")
	}
	sprite := 0
	if version == 1 {
		sprite = int(r.U(1))
	} else {
		sprite = int(r.U(2))
	}
	if sprite == 1 || sprite == 3 {
		return nil, unsupported("sprites")
	}
	if sprite == 2 {
		l.points, l.accuracy = int(r.U(6)), int(r.U(2))
		if r.Flag() || l.points > 3 {
			return nil, unsupported("such global motion")
		}
	}
	if r.Flag() {
		l.quantBits = int(r.U(4))
		if r.U(4) != 8 || l.quantBits < 3 || l.quantBits > 9 {
			return nil, unsupported("more than 8 bits")
		}
	}
	if l.weighted = r.Flag(); l.weighted {
		for i := range l.weights {
			if !r.Flag() {
				continue
			}
			// The list may stop early; the last weight then goes on.
			last := uint8(0)
			for k, at := range scans[0] {
				if last != 0 || k == 0 {
					v := uint8(r.U(8))
					if v == 0 {
						for _, at := range scans[0][k:] {
							l.weights[i][at] = last
						}
						break
					}
					last = v
				}
				l.weights[i][at] = last
			}
		}
	}
	if version != 1 {
		l.quarter = r.Flag()
	}
	if !r.Flag() {
		return nil, unsupported("complexity estimates")
	}
	l.marked = !r.Flag()
	if l.partitioned = r.Flag(); l.partitioned {
		if l.reversible = r.Flag(); l.reversible {
			return nil, unsupported("reversible codes")
		}
	}
	if version != 1 && r.U(2) != 0 {
		return nil, unsupported("changing references")
	}
	if r.Flag() {
		return nil, unsupported("layers")
	}
	if r.Over() || l.width == 0 || l.height == 0 {
		return nil, mpeg.Damaged("MPEG-4 layer")
	}
	return l, nil
}

// readHeader reads a picture's header. shown is false for one that repeats the last.
func (d *decoder) readHeader() (shown bool, err error) {
	switch d.dialect {
	case short:
		return true, d.readShort()
	case flash:
		return true, d.readFlash()
	}
	r, l := &d.r, d.layer
	if l == nil {
		return false, mpeg.Damaged("an MPEG-4 picture before any layer")
	}
	p := header{kind: int(r.U(2)), reach: [2]int{1, 1}}
	later := 0
	for r.Flag() {
		if later++; later > 3600 {
			return false, errPicture
		}
	}
	r.U(1)
	if r.Peek()<<l.bits>>31 == 0 {
		// Some streams were written with another clock than they say. What follows the ticks
		// is nearly always the same.
		skip, want := uint32(1<<5-1), uint32(0b11000)
		if p.kind == pictureP || p.kind == pictureS {
			skip, want = 0b110111, 0b110000
		}
		size := 5 + bits.Len32(want>>5)
		for n := 1; n < 16; n++ {
			if r.Peek()<<n>>(32-size)&skip == want {
				l.bits = n
				break
			}
		}
	}
	ticks := int(r.U(l.bits))
	r.U(1)
	if p.kind != pictureB {
		d.lastSecond = d.second
		d.second += later
		p.time = d.second*l.ticks + ticks
		if !r.Flag() {
			return false, nil
		}
		d.gap = p.time - d.last
		d.last = p.time
	} else {
		p.time = (d.lastSecond+later)*l.ticks + ticks
		if !r.Flag() {
			return false, nil
		}
		p.whole, p.since = d.gap, d.gap-(d.last-p.time)
		if d.tick == 0 {
			d.tick = max(1, p.since)
		}
	}
	if p.kind == pictureP || p.kind == pictureS && l.points > 0 {
		p.down = r.Flag()
	}
	p.limit = [8]int{99, 13, 15, 17, 19, 21, 23, 0}[r.U(3)]
	if l.interlaced {
		p.topFirst, p.alternate = r.Flag(), r.Flag()
	}
	if p.kind == pictureS && l.points > 0 {
		if err := d.readWarp(&p.warp); err != nil {
			return false, err
		}
	}
	p.qp = int(r.U(l.quantBits))
	if p.kind != pictureI {
		p.reach[0] = int(r.U(3))
	}
	if p.kind == pictureB {
		p.reach[1] = int(r.U(3))
	}
	if r.Over() || p.qp == 0 || p.reach[0] == 0 || p.reach[1] == 0 {
		return false, errPicture
	}
	d.pic = p
	return true, nil
}

var errPicture = mpeg.Damaged("MPEG-4 picture")

func (d *decoder) resize(width, height int) {
	if d.layer != nil && d.layer.width == width && d.layer.height == height {
		return
	}
	d.empty()
	d.layer = &layer{width: width, height: height, wide: (width + 15) / 16, high: (height + 15) / 16, ticks: 25, lowDelay: true, quantBits: 5}
}

func (d *decoder) readShort() error {
	r := &d.r
	if r.U(22) != 32 {
		return mpeg.Damaged("H.263 picture")
	}
	r.U(8 + 5)
	size := int(r.U(3))
	if size == 7 {
		return fmt.Errorf("H.263's second version: %w", codec.ErrUnsupported)
	}
	sizes := [6][2]int{1: {128, 96}, 2: {176, 144}, 3: {352, 288}, 4: {704, 576}, 5: {1408, 1152}}
	if size == 0 || size == 6 {
		return mpeg.Damaged("H.263 picture")
	}
	p := header{kind: int(r.U(1)), limit: 0, reach: [2]int{1, 1}}
	if r.U(4) != 0 {
		return fmt.Errorf("H.263's options: %w", codec.ErrUnsupported)
	}
	p.qp = int(r.U(5))
	if r.Flag() {
		return fmt.Errorf("several H.263 pictures in one: %w", codec.ErrUnsupported)
	}
	for r.Flag() {
		r.U(8)
	}
	if r.Over() || p.qp == 0 {
		return mpeg.Damaged("H.263 picture")
	}
	d.resize(sizes[size][0], sizes[size][1])
	d.layer.marked = true
	d.layer.aspect = [2]int{12, 11}
	d.pic = p
	return nil
}

func (d *decoder) readFlash() error {
	r := &d.r
	if r.U(17) != 1 {
		return mpeg.Damaged("Flash picture")
	}
	version := r.U(5)
	r.U(8)
	w, h := 0, 0
	switch size := r.U(3); size {
	case 0:
		w, h = int(r.U(8)), int(r.U(8))
	case 1:
		w, h = int(r.U(16)), int(r.U(16))
	default:
		s := [8][2]int{2: {352, 288}, 3: {176, 144}, 4: {128, 96}, 5: {320, 240}, 6: {160, 120}}[size]
		w, h = s[0], s[1]
	}
	kind := int(r.U(2))
	r.U(1)
	p := header{kind: min(kind, 1), qp: int(r.U(5)), reach: [2]int{1, 1}}
	for r.Flag() {
		r.U(8)
	}
	if r.Over() || p.qp == 0 || w == 0 || h == 0 || w*h > 1<<24 || kind == 3 || version > 1 {
		return mpeg.Damaged("Flash picture")
	}
	d.resize(w, h)
	d.layer.quarter = false
	d.pic = p
	d.pic.alternate = false
	d.pic.topFirst = version == 1 // Marks longer escapes; it has no fields.
	return nil
}

// picture decodes one picture and gives it its place.
func (d *decoder) picture(body []byte) (err error) {
	defer codec.Rescue(&err)
	d.r = bitstream.Reader{Data: body}
	shown, err := d.readHeader()
	if err != nil {
		return err
	}
	l, p := d.layer, &d.pic
	if !shown {
		if d.after == nil {
			return nil
		}
		// The one before goes on.
		f := d.pool.Take(l.wide*16, l.high*16, 1, 1)
		f.Copy(d.after)
		f.PTS, f.Hidden, f.Motion = d.pts, d.skip, d.stillness(f)
		d.place(f)
		return nil
	}
	if p.kind == pictureB {
		if d.skip || d.before == nil || d.after == nil {
			return nil
		}
		if p.whole <= 0 || p.since <= 0 || p.since >= p.whole {
			p.since, p.whole = 1, 2 // Times that contradict themselves.
		}
	}
	if p.kind != pictureI && d.after == nil {
		return mpeg.Damaged("a picture before any keyframe")
	}
	f := d.pool.Take(l.wide*16, l.high*16, 1, 1)
	f.PTS, f.Hidden, f.Interlaced = d.pts, d.skip, l.interlaced
	m, _ := f.Motion.(*motion)
	if n := l.wide * l.high; m == nil || len(m.vectors) != n || len(d.mbs) != n {
		m = &motion{vectors: make([][4]vector, n), still: make([]bool, n), fields: make([]fieldMotion, n)}
		d.mbs = make([]macroblock, n)
	}
	f.Motion = m
	d.current = f
	done := 0
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", codec.ErrDamaged, r)
			if codec.Loud {
				panic(r)
			}
		}
		// What is missing stays as it was.
		if done < len(d.mbs) {
			d.conceal(done)
		}
		d.current = nil
		if p.kind == pictureB {
			d.show(f)
			f.Release()
		} else {
			d.place(f)
		}
	}()
	done, err = d.macroblocks()
	return err
}

// stillness is the motion of a picture that is the one before again.
func (d *decoder) stillness(f *mpeg.Frame) *motion {
	n := d.layer.wide * d.layer.high
	m := &motion{vectors: make([][4]vector, n), still: make([]bool, n), fields: make([]fieldMotion, n)}
	for i := range m.still {
		m.still[i] = true
	}
	return m
}

func (d *decoder) conceal(from int) {
	m := d.current.Motion.(*motion)
	for at := from; at < len(d.mbs); at++ {
		m.vectors[at], m.still[at], m.fields[at] = [4]vector{}, true, fieldMotion{}
		x, y := at%d.layer.wide, at/d.layer.wide
		for i := range 3 {
			size := 16
			if i > 0 {
				size = 8
			}
			to := &d.current.Planes[i]
			for r := y * size; r < y*size+size; r++ {
				row := to.Data[r*to.Stride+x*size:][:size]
				if d.after != nil {
					copy(row, d.after.Planes[i].Data[r*to.Stride+x*size:][:size])
					continue
				}
				for k := range row {
					row[k] = 128
				}
			}
		}
	}
}

// place makes f the latest frame that others refer to. The one before it is due then.
func (d *decoder) place(f *mpeg.Frame) {
	if d.layer.lowDelay {
		d.show(f)
	} else if d.after != nil {
		d.show(d.after)
	}
	d.before.Release()
	d.before, d.after = d.after, f
}

func (d *decoder) show(f *mpeg.Frame) {
	if f.Hidden {
		return
	}
	p := f.Picture(d.layer.width, d.layer.height)
	p.Aspect = d.layer.aspect
	if d.dialect != full {
		p.Centred = true
	}
	d.out = append(d.out, p)
}

func (d *decoder) Flush() []*codec.Picture {
	if d.kept != nil {
		kept := d.kept
		d.kept, d.skip = nil, false
		_ = d.picture(kept)
	}
	d.empty()
	d.second, d.lastSecond, d.last, d.gap, d.tick = 0, 0, 0, 0, 0
	out := d.out
	d.out = nil
	return out
}

func (d *decoder) empty() {
	if d.after != nil && !d.layer.lowDelay {
		d.show(d.after)
	}
	d.before.Release()
	d.after.Release()
	d.before, d.after = nil, nil
}
