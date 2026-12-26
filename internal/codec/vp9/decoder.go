// Package vp9 decodes VP9 video, written from its specification (version 0.7): every
// profile, at 8 to 12 bits and in 4:2:0 to 4:4:4.
package vp9

import (
	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// picture is a frame being decoded or kept. Samples have 16 bits whatever their depth.
type picture struct {
	layout
	planes  [3][]uint16
	strides [3]int
	users   int
}

// decoder implements codec.Video.
type decoder struct {
	before   header // the last frame's
	slots    [8]*picture
	contexts [4]chances
	coder    coder
	started  bool

	free    []*picture
	buffers codec.Buffers
}

// New makes a decoder. The stream has all it needs in it.
func New([]byte) (codec.Video, error) { return &decoder{}, nil }

func (d *decoder) Decode(sample []byte, pts int64, skip bool) ([]*codec.Picture, error) {
	var out []*codec.Picture
	var failed error
	for _, data := range split(sample) {
		p, err := d.frame(data, skip)
		if err != nil && failed == nil {
			failed = err
		}
		if p == nil {
			continue
		}
		if !skip {
			out = append(out, d.convert(p, pts))
		}
		d.release(p)
	}
	return out, failed
}

// split takes apart a sample that has several frames in it, most of them not shown (annex B).
func split(sample []byte) [][]byte {
	n := len(sample)
	if n == 0 {
		return nil
	}
	mark := sample[n-1]
	count, size := int(mark&7)+1, int(mark>>3&3)+1
	index := 2 + count*size
	if mark>>5 != 6 || n < index || sample[n-index] != mark {
		return [][]byte{sample}
	}
	sizes := sample[n-index+1:]
	sample = sample[:n-index]
	var frames [][]byte
	for range count {
		length := 0
		for i := range size {
			length |= int(sizes[i]) << (8 * i)
		}
		sizes = sizes[size:]
		if length > len(sample) {
			length = len(sample)
		}
		if length > 0 {
			frames = append(frames, sample[:length])
		}
		sample = sample[length:]
	}
	return frames
}

// frame decodes a frame, and returns the one to show, if any, with a user for the caller.
func (d *decoder) frame(data []byte, unseen bool) (*picture, error) {
	h, size, err := d.header(data)
	if err != nil {
		return nil, err
	}
	if h.existing >= 0 {
		p := d.slots[h.existing]
		if p == nil {
			return nil, damaged("a frame that was never decoded")
		}
		p.users++
		return p, nil
	}
	if h.compressed > len(data)-size {
		return nil, damaged("size of the compressed header")
	}
	same := d.started && d.before.width == h.width && d.before.height == h.height
	c := &d.coder
	c.inherit = same && d.before.show && !h.resilient && !h.intra
	afterKey := d.before.key
	p := d.fresh(h.layout)
	c.ready(h, p, !same)
	d.before, d.started = *h, true
	for i, slot := range h.refs {
		c.refs[last+i] = d.slots[slot]
	}
	if h.intra || h.resilient {
		if h.key || h.resilient || h.reset == 3 {
			d.contexts = [4]chances{usual, usual, usual, usual}
		} else if h.reset == 2 {
			d.contexts[h.context] = usual
		}
		h.context = 0
	}
	c.chances = d.contexts[h.context]
	c.parse = unseen && h.refresh == 0
	if err = c.frame(data[size:][:h.compressed], data[size+h.compressed:]); err == nil {
		if !h.resilient && !h.parallel {
			c.adapt(&d.contexts[h.context], afterKey)
		}
		if h.keep {
			d.contexts[h.context] = c.chances
		}
	}
	if h.enabled {
		c.map_, c.lastMap = c.lastMap, c.map_
	}
	if !c.parse {
		c.smooth()
	}
	for i := range d.slots {
		if h.refresh>>i&1 != 0 {
			d.release(d.slots[i])
			d.slots[i] = p
			p.users++
		}
	}
	if !h.show {
		d.release(p)
		return nil, err
	}
	return p, err
}

// convert makes a picture in 8 bits and 4:2:0.
func (d *decoder) convert(p *picture, pts int64) *codec.Picture {
	out := d.buffers.Picture(&codec.Deep{
		Planes: p.planes, Strides: p.strides, Width: p.width, Height: p.height,
		SubX: p.subX, SubY: p.subY, Depth: [3]int{p.depth, p.depth, p.depth},
	})
	out.PTS, out.Full = pts, p.full
	out.Transfer, out.Primaries = 2, 2
	out.Matrix = [8]int{2, 5, 1, 6, 7, 9, 2, 0}[p.space]
	return out
}

func (d *decoder) Flush() []*codec.Picture {
	for i, p := range d.slots {
		d.release(p)
		d.slots[i] = nil
	}
	return nil
}

// fresh is an unused picture, with one user. Its planes have room for whole 64x64 squares.
func (d *decoder) fresh(l layout) *picture {
	w, h := (l.width+63)&^63, (l.height+63)&^63
	for len(d.free) > 0 {
		p := d.free[len(d.free)-1]
		d.free = d.free[:len(d.free)-1]
		if p.strides[0] == w && len(p.planes[0]) == w*h && p.subX == l.subX && p.subY == l.subY {
			p.layout, p.users = l, 1
			return p
		}
	}
	p := &picture{layout: l, users: 1}
	for plane := range p.planes {
		w, h := w, h
		if plane > 0 {
			w, h = w>>l.subX, h>>l.subY
		}
		p.planes[plane], p.strides[plane] = make([]uint16, w*h), w
	}
	return p
}

func (d *decoder) release(p *picture) {
	if p == nil {
		return
	}
	if p.users--; p.users == 0 {
		d.free = append(d.free, p)
	}
}
