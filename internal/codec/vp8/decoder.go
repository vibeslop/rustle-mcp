// Package vp8 decodes VP8 video, written from RFC 6386.
package vp8

import (
	"fmt"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
)

func damaged(what string) error { return fmt.Errorf("vp8: %s: %w", what, codec.ErrDamaged) }

// Which frame a macroblock is predicted from.
const (
	intra = iota
	last
	golden
	altered
)

// picture is a frame being decoded, kept or shown.
type picture struct {
	// planes have room for whole macroblocks.
	planes  [3][]uint8
	strides [3]int
	users   int
}

// chances are the probabilities a frame may change for those after it.
type chances struct {
	tokens [4][8][3][11]uint8
	motion [2][19]uint8
	luma   [4]uint8
	chroma [3]uint8
}

// header is what a frame says of itself (19.2). The fields of the second group stay as they
// are until a frame changes them.
type header struct {
	key, show    bool
	version      int
	simple       bool
	level, sharp int
	partitions   int
	index        int
	deltas       [5]int // y dc, y2 dc, y2 ac, chroma dc, chroma ac
	refresh      [4]bool
	copied       [4]int // golden and altered: 1 to take the last frame, 2 the other of them
	updateMap    bool
	mapChances   [3]uint8
	skips        bool // whether macroblocks say that they have no coefficients
	// The chances of a macroblock saying so, being predicted from another frame, from one
	// other than the last, and from the altered one.
	skip, moving, older, altered uint8

	segmented     bool
	absolute      bool
	segmentIndex  [4]int
	segmentLevel  [4]int
	adjusted      bool
	refAdjust     [4]int
	modeAdjust    [4]int
	flipped       [4]bool // whether motion against this frame runs the other way
	width, height int
	across, down  int     // in macroblocks
	chances               // of this frame
	saved         chances // of the next, when this one keeps its own to itself
	restore       bool
}

// decoder implements codec.Video.
type decoder struct {
	header
	modes  bitstream.Boolean
	tokens [8]bitstream.Boolean
	refs   [4]*picture // by last, golden and altered
	now    *picture

	blocks []macroblock // with a row above and a column to the left
	stride int
	// What the parts above and to the left had: modes in keyframes, and whether there were
	// coefficients (4 luma, 2 and 2 chroma, 1 of the second order).
	aboveParts []uint8
	leftParts  [4]uint8
	aboveAny   [][9]uint8
	leftAny    [9]uint8
	parts      [16]uint8
	steps      [4]steps
	residual   residual

	// Room for one block's prediction: the samples around it, and those between the two
	// directions of a filter.
	work    [workStride * 17]uint8
	around  [21 * 21]uint8
	between [21 * 16]uint8

	mu   sync.Mutex // callers release pictures from anywhere
	free []*picture
}

// New makes a decoder. The stream has all it needs in it.
func New([]byte) (codec.Video, error) { return &decoder{}, nil }

func (d *decoder) Decode(sample []byte, pts int64, skip bool) ([]*codec.Picture, error) {
	if len(sample) == 0 {
		return nil, nil // a dropped frame: the one before stays up
	}
	err := d.frame(sample, skip)
	if d.restore {
		d.chances, d.restore = d.saved, false
	}
	p := d.now
	d.now = nil
	if p == nil || skip || !d.show {
		d.release(p)
		return nil, err
	}
	return []*codec.Picture{{
		Y: p.planes[0], U: p.planes[1], V: p.planes[2], StrideY: p.strides[0], StrideC: p.strides[1],
		Width: d.width, Height: d.height, PTS: pts, Matrix: 2, Transfer: 2, Primaries: 2,
		Release: sync.OnceFunc(func() { d.release(p) }),
	}}, err
}

func (d *decoder) Flush() []*codec.Picture {
	for i, p := range d.refs {
		d.release(p)
		d.refs[i] = nil
	}
	return nil
}

func (d *decoder) frame(data []byte, unseen bool) error {
	data, err := d.start(data)
	if err != nil {
		return err
	}
	if unseen && !d.updateMap && d.refresh == [4]bool{} && d.copied == [4]int{} {
		return nil // no other frame needs it
	}
	if err = d.split(data); err != nil {
		return err
	}
	d.now = d.fresh()
	d.quantizers()
	clear(d.aboveParts)
	clear(d.aboveAny)
	for y := range d.down {
		d.leftParts, d.leftAny = [4]uint8{}, [9]uint8{}
		tokens := &d.tokens[y&(d.partitions-1)]
		for x := range d.across {
			at := (y+1)*d.stride + x + 1
			m := &d.blocks[at]
			empty := d.mode(m, at, x, y)
			d.coefficients(tokens, m, x, empty)
			if m.ref == intra {
				d.intra(m, x, y)
			} else {
				d.inter(m, x, y)
			}
		}
	}
	if d.level > 0 {
		d.smooth()
	}
	d.replace()
	return nil
}

// replace moves the frames that later ones are predicted from (9.7).
func (d *decoder) replace() {
	next := d.refs
	for _, to := range [2]int{golden, altered} {
		switch d.copied[to] {
		case 1:
			next[to] = d.refs[last]
		case 2:
			next[to] = d.refs[golden+altered-to]
		}
	}
	for to := last; to <= altered; to++ {
		if d.refresh[to] {
			next[to] = d.now
		}
		if next[to] != nil {
			d.mu.Lock()
			next[to].users++
			d.mu.Unlock()
		}
	}
	for _, p := range d.refs {
		d.release(p)
	}
	d.refs = next
}

// fresh is an unused picture of the present size, with one user.
func (d *decoder) fresh() *picture {
	w, h := d.across*16, d.down*16
	d.mu.Lock()
	defer d.mu.Unlock()
	for len(d.free) > 0 {
		p := d.free[len(d.free)-1]
		d.free = d.free[:len(d.free)-1]
		if p.strides[0] == w && len(p.planes[0]) == w*h {
			p.users = 1
			return p
		}
	}
	return &picture{
		planes:  [3][]uint8{make([]uint8, w*h), make([]uint8, w*h/4), make([]uint8, w*h/4)},
		strides: [3]int{w, w / 2, w / 2}, users: 1,
	}
}

func (d *decoder) release(p *picture) {
	if p == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.users--; p.users == 0 {
		d.free = append(d.free, p)
	}
}
