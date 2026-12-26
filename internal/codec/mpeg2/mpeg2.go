// Package mpeg2 decodes MPEG-2 and MPEG-1 video (ITU-T H.262, ISO/IEC 11172-2), written from
// the specification.
package mpeg2

import (
	"bytes"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/mpeg"
)

// What picture_structure and the kinds of motion say.
const (
	topField = 1 + iota
	bottomField
	wholeFrame
)

const (
	fieldMotion = 1 + iota
	frameMotion // in a frame; two halves in a field
	dualPrime
)

const (
	pictureI = 1 + iota
	pictureP
	pictureB
)

// Bits of a macroblock's kind.
const (
	newScale = 1 << iota
	forward
	backward
	coded
	intra
)

// sequence is what holds for a stretch of video.
type sequence struct {
	width, height int
	wide, high    int // in macroblocks
	shape         int // aspect_ratio_information
	old           bool
	progressive   bool
	chroma        int // 1 is 4:2:0, 2 is 4:2:2, 3 is 4:4:4
	lowDelay      bool
	matrix        int
	transfer      int
	primaries     int
	// weights are intra luma, other luma, intra chroma, other chroma.
	weights [4][64]uint8
}

// header is a picture's.
type header struct {
	kind        int
	place       int // temporal_reference
	reach       [2][2]int
	fullPel     [2]bool
	precision   int
	structure   int
	topFirst    bool
	frameOnly   bool // frame_pred_frame_dct
	concealed   bool
	steps       bool // q_scale_type
	otherLevels bool // intra_vlc_format
	scan        int
	progressive bool
	closed      bool
	begun       bool // its slices have started
}

type decoder struct {
	seq   sequence
	ready bool // a sequence header has been read
	pic   header
	pool  mpeg.Pool
	// before and after are the last two I or P frames in display order.
	before, after *mpeg.Frame
	current       *mpeg.Frame
	fields        int // of current, that are decoded: a bit each
	kind          int // of current
	closed        bool
	out           []*codec.Picture
	pts           int64
	skip          bool
	drop          bool // the current picture isn't decoded

	r        bitstream.Reader
	views    [3]mpeg.Plane // what is decoded into: the frame or a field
	done     []bool
	mbHigh   int
	scale    int32
	dc       [3]int32
	pmv      [2][2][2]int
	selected [2][2]int
	delta    [2]int
	last     int // the previous macroblock's kind
	block    [64]int32
}

var (
	incrementCodes = mpeg.NewCodes(increments)
	kindCodes      = [4]*mpeg.Codes{pictureI: mpeg.NewCodes(kindsI), pictureP: mpeg.NewCodes(kindsP), pictureB: mpeg.NewCodes(kindsB)}
	patternCodes   = mpeg.NewCodes(patterns)
	motionCodes    = mpeg.NewCodes(motions)
	sizeCodes      = [2]*mpeg.Codes{mpeg.NewCodes(sizesLuma), mpeg.NewCodes(sizesChroma)}
	levelCodes     = [2]*mpeg.Codes{mpeg.NewCodes(levelsZero), mpeg.NewCodes(levelsOne)}
)

// New makes a decoder. config may hold the sequence's headers, as MP4 files have them.
func New(config []byte) (codec.Video, error) {
	d := &decoder{}
	if len(config) > 0 {
		_, _ = d.Decode(config, 0, true)
		d.out, d.drop = nil, false
	}
	return d, nil
}

func (d *decoder) Decode(sample []byte, pts int64, skip bool) (_ []*codec.Picture, err error) {
	d.pts, d.skip = pts, skip
	units(sample, func(code byte, body []byte) {
		if e := d.unit(code, body); e != nil && err == nil {
			err = e
		}
	})
	if d.current != nil && d.fields == wholeFrame {
		d.finish()
	}
	out := d.out
	d.out = nil
	return out, err
}

// units calls each with every start code and what follows it.
func units(sample []byte, each func(code byte, body []byte)) {
	next := func(at int) int {
		if k := bytes.Index(sample[at:], []byte{0, 0, 1}); k >= 0 {
			return at + k
		}
		return len(sample)
	}
	for at := next(0); at+4 <= len(sample); {
		end := next(at + 4)
		each(sample[at+3], sample[at+4:end])
		at = end
	}
}

func (d *decoder) unit(code byte, body []byte) (err error) {
	defer codec.Rescue(&err)
	d.r = bitstream.Reader{Data: body}
	r := &d.r
	switch {
	case code == 0xb3:
		return d.sequence(r)
	case code == 0xb5:
		return d.extension(r)
	case code == 0xb8:
		r.U(25)
		d.closed = r.Flag()
	case code == 0x00:
		return d.picture(r)
	case code <= 0xaf && d.ready:
		if !d.pic.begun {
			if d.pic.kind == 0 {
				return nil
			}
			if err := d.begin(); err != nil {
				return err
			}
		}
		if d.drop || d.current == nil {
			return nil
		}
		return d.slice(int(code))
	}
	return nil
}

func (d *decoder) sequence(r *bitstream.Reader) error {
	if d.current != nil {
		d.finish()
	}
	s := sequence{width: int(r.U(12)), height: int(r.U(12)), old: true, progressive: true, chroma: 1, matrix: 2, transfer: 2, primaries: 2}
	s.shape = int(r.U(4))
	r.U(4 + 18) // frame rate and bit rate
	r.U(1 + 10 + 1)
	load := func(to int, usual func(i int) uint8) {
		given := r.Flag()
		for i, at := range scans[0] {
			if given {
				s.weights[to][at] = uint8(r.U(8))
			} else {
				s.weights[to][i] = usual(i)
			}
		}
		s.weights[to+2] = s.weights[to]
	}
	load(0, func(i int) uint8 { return usualIntra[i] })
	load(1, func(int) uint8 { return 16 })
	if r.Over() || s.width == 0 || s.height == 0 {
		return mpeg.Damaged("MPEG-2 sequence header")
	}
	if d.ready && !d.seq.old {
		// What the extension adds is the same again in every one of them; until it comes the
		// frames must not change size.
		o := &d.seq
		if o.width&4095 == s.width && o.height&4095 == s.height {
			weights := s.weights
			s = *o
			s.weights = weights
		}
	}
	d.seq, d.ready = s, true
	d.shape()
	return nil
}

func (d *decoder) shape() {
	s := &d.seq
	s.wide, s.high = (s.width+15)/16, (s.height+15)/16
	if !s.progressive {
		s.high = (s.height + 31) / 32 * 2
	}
}

func (d *decoder) extension(r *bitstream.Reader) error {
	s := &d.seq
	switch r.U(4) {
	case 1:
		if d.current != nil {
			d.finish()
		}
		r.U(8)
		s.old, s.progressive, s.chroma = false, r.Flag(), int(r.U(2))
		if s.chroma == 0 {
			s.chroma = 1
		}
		s.width, s.height = s.width&4095|int(r.U(2))<<12, s.height&4095|int(r.U(2))<<12
		r.U(12 + 1 + 8)
		s.lowDelay = r.Flag()
		d.shape()
	case 2:
		r.U(3)
		if r.Flag() {
			s.primaries, s.transfer, s.matrix = int(r.U(8)), int(r.U(8)), int(r.U(8))
		}
	case 3:
		for i := range 4 {
			if !r.Flag() {
				continue
			}
			for _, at := range scans[0] {
				v := uint8(r.U(8))
				s.weights[i][at] = v
				if i < 2 {
					s.weights[i+2][at] = v
				}
			}
		}
	case 8:
		p := &d.pic
		if p.begun {
			return errSlice
		}
		for i := range 2 {
			for k := range 2 {
				p.reach[i][k] = int(r.U(4))
			}
		}
		p.fullPel = [2]bool{}
		p.precision, p.structure = int(r.U(2)), int(r.U(2))
		p.topFirst, p.frameOnly, p.concealed, p.steps, p.otherLevels = r.Flag(), r.Flag(), r.Flag(), r.Flag(), r.Flag()
		p.scan = int(r.U(1))
		r.U(2)
		p.progressive = r.Flag()
		if p.structure == 0 {
			p.structure = wholeFrame
		}
	}
	return nil
}

func (d *decoder) picture(r *bitstream.Reader) error {
	if !d.ready {
		return nil
	}
	if d.current != nil {
		d.conceal()
	}
	p := header{place: int(r.U(10)), kind: int(r.U(3)), structure: wholeFrame, frameOnly: true, progressive: true, topFirst: true, closed: d.closed}
	r.U(16)
	for i := range 2 {
		if p.kind == pictureP && i == 0 || p.kind == pictureB {
			p.fullPel[i] = r.Flag()
			n := int(r.U(3))
			p.reach[i] = [2]int{n, n}
		}
	}
	if r.Over() || p.kind < pictureI || p.kind > pictureB {
		d.pic.kind = 0
		return mpeg.Damaged("MPEG-2 picture header")
	}
	d.pic = p
	return nil
}

// begin starts a picture at its first slice, when all its headers are read.
func (d *decoder) begin() error {
	p, s := &d.pic, &d.seq
	p.begun = true
	if s.high&1 == 1 {
		p.structure = wholeFrame // A height that has no fields.
	}
	second := d.current != nil && p.structure != wholeFrame && d.fields != 0 && d.fields&p.structure == 0
	if d.current != nil && !second {
		d.finish() // one whose other half never came
	}
	if !second {
		d.fields = 0
		if d.drop = p.kind == pictureB && d.skip; d.drop {
			return nil
		}
		if d.after != nil && !d.after.Fits(s.wide*16, s.high*16, b2i(s.chroma < 3), b2i(s.chroma < 2)) {
			now := *p
			d.empty()
			d.pic, p = now, &d.pic
		}
		if p.kind == pictureB && (d.after == nil || d.before == nil && !p.closed) {
			// It leans on a frame from before the keyframe that decoding began with.
			d.drop = true
			return nil
		}
		if p.kind == pictureP && d.after == nil {
			d.drop = true
			return mpeg.Damaged("a picture before any keyframe")
		}
		d.current = d.pool.Take(s.wide*16, s.high*16, b2i(s.chroma < 3), b2i(s.chroma < 2))
		d.current.PTS, d.current.Hidden, d.current.Interlaced = d.pts, d.skip, !s.progressive && !p.progressive
		d.drop, d.kind = false, p.kind
	} else if d.drop {
		return nil
	} else if d.pts != d.current.PTS {
		d.current.Second, d.current.Hidden = d.pts, d.current.Hidden && d.skip
	}
	d.fields |= p.structure
	d.views = d.current.Planes
	d.mbHigh = s.high
	if p.structure != wholeFrame {
		d.mbHigh /= 2
		for i := range d.views {
			d.views[i] = d.views[i].Field(p.structure - topField)
		}
	}
	if n := s.wide * d.mbHigh; cap(d.done) < n {
		d.done = make([]bool, n)
	} else {
		d.done = d.done[:n]
		clear(d.done)
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// conceal fills what no slice has covered from the frame before.
func (d *decoder) conceal() {
	from := d.after
	if d.pic.kind == pictureB && d.before != nil {
		from = d.before
	}
	for at, done := range d.done {
		if done {
			continue
		}
		d.done[at] = true
		x, y := at%d.seq.wide, at/d.seq.wide
		for i, to := range d.views {
			w, h := to.Width/d.seq.wide, to.Height/d.mbHigh
			for r := y * h; r < y*h+h; r++ {
				row := to.Data[r*to.Stride+x*w:][:w]
				if from != nil && from != d.current {
					src := from.Planes[i]
					if d.pic.structure != wholeFrame {
						src = src.Field(d.pic.structure - topField)
					}
					copy(row, src.Data[r*src.Stride+x*w:][:w])
					continue
				}
				for k := range row {
					row[k] = 128
				}
			}
		}
	}
}

// finish gives the current frame its place: a B picture is shown at once, any other when the
// next of its like comes.
func (d *decoder) finish() {
	f := d.current
	d.conceal()
	d.current = nil
	if d.fields != wholeFrame { // One field alone: its rows stand in for the other's.
		for _, p := range f.Planes {
			for y := 0; y+1 < p.Height; y += 2 {
				from, to := y, y+1
				if d.fields == bottomField {
					from, to = to, from
				}
				copy(p.Data[to*p.Stride:][:p.Width], p.Data[from*p.Stride:][:p.Width])
			}
		}
		f.Interlaced = false
	}
	if d.kind == pictureB {
		d.show(f)
		f.Release()
		return
	}
	if d.after != nil && !d.seq.lowDelay {
		d.show(d.after)
	}
	if d.seq.lowDelay {
		d.show(f)
	}
	d.before.Release()
	d.before, d.after = d.after, f
}

func (d *decoder) show(f *mpeg.Frame) {
	if f.Hidden {
		return
	}
	s := &d.seq
	p := f.Picture(min(s.width, f.Planes[0].Width), min(s.height, f.Planes[0].Height))
	p.Matrix, p.Transfer, p.Primaries, p.Centred = s.matrix, s.transfer, s.primaries, s.old
	if s.old {
		// MPEG-1 gives a pixel's height over its width.
		if v := [16]int{3: 7031, 5: 7615, 6: 8055, 8: 8950, 9: 9157, 10: 9815, 11: 10255, 12: 10695, 13: 10950, 14: 11575, 4: 7615, 2: 6735}[s.shape]; v > 0 {
			p.Aspect = [2]int{10000, v}
		}
	} else if s.shape >= 2 && s.shape <= 4 {
		of := [3][2]int{{4, 3}, {16, 9}, {221, 100}}[s.shape-2]
		p.Aspect = [2]int{of[0] * s.height, of[1] * s.width}
	}
	d.out = append(d.out, p)
}

func (d *decoder) Flush() []*codec.Picture {
	out := d.empty()
	d.out = nil
	return out
}

func (d *decoder) empty() []*codec.Picture {
	if d.current != nil {
		d.finish()
	}
	if d.after != nil && !d.seq.lowDelay {
		d.show(d.after)
	}
	d.before.Release()
	d.after.Release()
	d.before, d.after, d.closed, d.drop = nil, nil, false, false
	d.pic = header{}
	return d.out
}
