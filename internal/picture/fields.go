package picture

import "github.com/vibeslop/rustle-mcp/v2/internal/codec"

// block is the size of the areas of an interlaced frame that are looked at for movement.
const block = 8

// still makes an interlaced frame one moment. Its odd rows were filmed a little after the
// others, so whatever moved is torn into a comb. There the odd rows are made anew from the
// rows around them; everywhere else both fields stay, and with them the full detail.
func still(p *codec.Picture) *codec.Picture {
	across, down := p.Width/block, p.Height/block
	if across < 2 || down < 2 {
		return p
	}
	const (
		calm = iota
		leaning
		torn
	)
	state := make([]uint8, across*down)
	any := false
	for by := range down {
		for bx := range across {
			count := 0
			for y := by * block; y < min(by*block+block, p.Height-3); y++ {
				var r [4][]byte
				for i := range r {
					r[i] = p.Y[(y+i)*p.StrideY+bx*block:][:block]
				}
				for x := range block {
					if combed(int(r[0][x]), int(r[1][x]), int(r[2][x]), int(r[3][x])) {
						count++
					}
				}
			}
			switch {
			case count >= block:
				state[by*across+bx], any = torn, true
			case count > 0:
				state[by*across+bx] = leaning
			}
		}
	}
	if !any {
		return p
	}
	out := *p
	out.Y = append([]byte(nil), p.Y[:min(len(p.Y), p.Height*p.StrideY)]...)
	ch, smaller := (p.Height+1)/2, 2
	if p.Whole {
		ch, smaller = p.Height, 1
	}
	out.U = append([]byte(nil), p.U[:min(len(p.U), ch*p.StrideC)]...)
	out.V = append([]byte(nil), p.V[:min(len(p.V), ch*p.StrideC)]...)
	near := func(bx, by int) bool {
		for y := max(0, by-1); y <= min(down-1, by+1); y++ {
			for x := max(0, bx-1); x <= min(across-1, bx+1); x++ {
				if state[y*across+x] == torn {
					return true
				}
			}
		}
		return false
	}
	for by := range down {
		for bx := range across {
			if s := state[by*across+bx]; s == calm || s == leaning && !near(bx, by) {
				continue
			}
			// The last blocks take what is left over.
			w, h := block, block
			if bx == across-1 {
				w = p.Width - bx*block
			}
			if by == down-1 {
				h = p.Height - by*block
			}
			mend(out.Y, p.StrideY, bx*block, by*block, w, h, p.Height)
			for _, c := range [2][]byte{out.U, out.V} {
				mend(c, p.StrideC, bx*block/smaller, by*block/smaller, (w+smaller-1)/smaller, (h+smaller-1)/smaller, ch)
			}
		}
	}
	return &out
}

// combed is whether four samples one below the other go to and fro between two fields. A
// thin line does it once, a comb goes on.
func combed(a, b, c, d int) bool {
	step := a - b
	if step < 0 {
		a, b, c, d, step = -a, -b, -c, -d, -step
	}
	return step > 10 && c-b > step/2 && c-d > step/2 && a-c < step/2 && b-d < step/2 && b-d > -step/2
}

// mend makes the odd rows of an area the mean of the rows above and below.
func mend(d []byte, stride, x, y, w, h, height int) {
	for r := y | 1; r < y+h; r += 2 {
		above := d[(r-1)*stride+x:][:w]
		row, below := d[r*stride+x:][:w], above
		if r+1 < height {
			below = d[(r+1)*stride+x:][:w]
		}
		for k := range row {
			row[k] = byte((int(above[k]) + int(below[k]) + 1) / 2)
		}
	}
}
