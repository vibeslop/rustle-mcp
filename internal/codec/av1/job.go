package av1

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// job decodes one frame. Several run at once: each waits for what it takes from earlier ones.
type job struct {
	seq   *sequence
	h     *header
	cur   *frame
	from  [8]*frame // by name, lastFrame to altrefFrame
	parts [][]byte  // the tiles
	have  int
	pool  *rasters
	err   error

	// What the tiles share.
	grid         []*block
	interTx      []uint8
	txTypes      []uint8
	filterTx     [3][]uint8
	cdefIndex    []int8
	cdefStride   int
	starting     cdfs
	lastSegments []uint8
	scales       [8]scale
	shears       [8]shear
	motionField  []moved
	away         [8]int
	units        [3][]unit
	unitCols     [3]int
	unitRows     [3]int
	squares      [3][]uint16 // see keepSquares
	stripes      [3][]uint16 // and keepStripes

	tiles  []*tile
	curves curves
}

func (d *job) sub(plane int) (x, y int) { return d.seq.sub(plane) }

func (d *job) run() {
	h, f := d.h, d.cur
	defer close(f.done)
	func() {
		defer close(f.parsed)
		defer codec.Rescue(&d.err)
		f.raster = d.pool.get(h.width, h.height, &d.seq.layout)
		d.ready()
		for _, r := range d.from {
			if r != nil {
				<-r.done
			}
		}
		d.err = d.decodeTiles()
		d.keepMotion(f)
		if h.segments && !h.updateMap {
			if clear(f.segments); d.lastSegments != nil {
				copy(f.segments, d.lastSegments)
			}
		}
	}()
	if d.err == nil {
		d.err = d.smooth()
	}
	if l := &d.seq.layout; d.err != nil && !f.fits(rasterSize(h.upscaled, h.height), l) {
		// It never got its full width, which whoever refers to it counts on.
		d.pool.put(f.raster)
		f.raster = d.pool.get(h.upscaled, h.height, l)
	}
}

// ready sets up what the tiles share.
func (d *job) ready() {
	h, f, s := d.h, d.cur, d.seq
	f.segments = sized(f.segments, h.miRows*h.miCols)
	clear(f.segments)
	d.lastSegments = nil
	if h.primary == noPrimary {
		d.starting.begin(h.quant)
	} else {
		r := d.from[lastFrame+h.primary]
		<-r.parsed
		d.starting = r.cdfs
		if h.segments && r.miRows == h.miRows && r.miCols == h.miCols {
			d.lastSegments = r.segments
		}
	}
	f.cdfs = d.starting

	units := h.miRows * h.miCols
	d.grid, d.interTx, d.txTypes = sized(d.grid, units), sized(d.interTx, units), sized(d.txTypes, units)
	clear(d.grid)
	for p := range s.count {
		subX, subY := s.sub(p)
		d.filterTx[p] = sized(d.filterTx[p], (h.miRows>>subY)*(h.miCols>>subX))
		clear(d.filterTx[p])
		if h.restore[p] != restoreNone {
			count := func(size int) int { return max((size+h.restoreSize[p]/2)/h.restoreSize[p], 1) }
			d.unitCols[p], d.unitRows[p] = count((h.upscaled+subX)>>subX), count((h.height+subY)>>subY)
			d.units[p] = sized(d.units[p], d.unitCols[p]*d.unitRows[p])
			clear(d.units[p])
		}
	}
	d.cdefStride = (h.miCols + 15) >> 4
	d.cdefIndex = sized(d.cdefIndex, d.cdefStride*((h.miRows+15)>>4))
	for i := range d.cdefIndex {
		d.cdefIndex[i] = -1
	}
	if !h.intra {
		for ref := lastFrame; ref <= altrefFrame; ref++ {
			r := d.from[ref]
			d.scales[ref] = scaleTo(r.upscaled, r.height, h.width, h.height)
			d.shears[ref] = h.warps[ref].shear()
		}
		if h.useRefMvs {
			d.estimateMotion()
		}
	}
}

// rasters are the samples of frames that are done with, for later ones.
type rasters struct {
	mu   sync.Mutex
	free []raster
}

func (r *rasters) put(p raster) {
	if p.planes[0] == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free = append(r.free, p)
}

// rasterSize has room for whole superblocks of the largest size.
func rasterSize(width, height int) [2]int {
	return [2]int{(width+127)&^127 + 32, (height + 127) &^ 127}
}

// get is unused memory for a frame.
func (r *rasters) get(width, height int, l *layout) raster {
	size := rasterSize(width, height)
	w, h := size[0], size[1]
	r.mu.Lock()
	for len(r.free) > 0 {
		p := r.free[len(r.free)-1]
		r.free = r.free[:len(r.free)-1]
		if p.fits(size, l) {
			r.mu.Unlock()
			return p
		}
	}
	r.mu.Unlock()
	var p raster
	for plane := range l.count {
		subX, subY := l.sub(plane)
		p.planes[plane], p.strides[plane] = make([]uint16, (w>>subX)*(h>>subY)), w>>subX
	}
	return p
}

func (p *raster) fits(size [2]int, l *layout) bool {
	w, h := size[0], size[1]
	return p.strides[0] == w && len(p.planes[0]) == w*h &&
		(l.count == 1 || p.strides[1] == w>>l.subX && len(p.planes[1]) == (w>>l.subX)*(h>>l.subY))
}

func (d *job) decodeTiles() error {
	h := d.h
	cols := len(h.colStarts) - 1
	workers := min(len(d.parts), runtime.GOMAXPROCS(0))
	for len(d.tiles) < workers {
		d.tiles = append(d.tiles, &tile{job: d})
	}
	scansOnce.Do(makeScans)
	errs := make([]error, workers)
	work := func(worker int, next *atomic.Int32) {
		defer codec.Rescue(&errs[worker])
		t := d.tiles[worker]
		t.ready()
		for {
			i := int(next.Add(1)) - 1
			if i >= len(d.parts) {
				return
			}
			t.decode(d.parts[i], i/cols, i%cols)
			if i == h.updateTile && !h.noFinalUpdate {
				d.cur.cdfs = t.cdfs
				d.cur.cdfs.settle()
			}
		}
	}
	together(workers, work)
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// ready gets a tile's own memory to the size of the frame.
func (t *tile) ready() {
	t.used = 0
	cols := t.h.miCols + 64
	for p := range 3 {
		if len(t.aboveLevel[p]) < cols {
			t.aboveLevel[p], t.aboveDc[p] = make([]uint8, cols), make([]uint8, cols)
			t.leftLevel[p], t.leftDc[p] = make([]uint8, 64), make([]uint8, 64)
		}
	}
	if len(t.aboveSeg) < cols {
		t.aboveSeg, t.leftSeg = make([]uint8, cols), make([]uint8, 64)
	}
}

// together runs workers side by side, which take what there is to do in turn.
func together(workers int, work func(worker int, next *atomic.Int32)) {
	var next atomic.Int32
	if workers <= 1 {
		work(0, &next)
		return
	}
	var group sync.WaitGroup
	for i := range workers {
		group.Go(func() { work(i, &next) })
	}
	group.Wait()
}

// keepMotion saves the vectors that later frames may guess theirs from (7.19).
func (d *job) keepMotion(f *frame) {
	h := d.h
	w, high := h.miCols>>1, h.miRows>>1
	f.motion = sized(f.motion, w*high)
	if h.intra {
		clear(f.motion)
		return
	}
	var past [8]bool
	for ref := lastFrame; ref <= altrefFrame; ref++ {
		past[ref] = d.seq.distance(h.hints[ref], h.orderHint) < 0
	}
	const most = 1<<12 - 1
	for y := range high {
		row := f.motion[y*w:][:w]
		line := d.grid[(2*y+1)*h.miCols:][:h.miCols]
		for x := range row {
			row[x] = kept{}
			b := line[2*x+1]
			if b == nil {
				continue
			}
			for list, ref := range b.refs {
				if ref > intraFrame && past[ref] {
					if v := b.mvs[list]; abs(int(v.y)) <= most && abs(int(v.x)) <= most {
						row[x] = kept{v, ref}
					}
				}
			}
		}
	}
}
