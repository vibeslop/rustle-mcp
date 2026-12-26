// Package still decodes the video formats in which each frame is a picture of its own, or
// drawn over the one before: Motion JPEG, PNG, GIF and uncompressed frames. The pictures
// themselves are read by Go's image packages.
package still

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"

	"github.com/vibeslop/rustle-mcp/v2/internal/codec"
)

// frames is a codec.Video that shows each frame as soon as it has it.
type frames struct {
	decode func(sample []byte, skip bool) (*codec.Picture, error)
	reset  func()
}

func (f *frames) Decode(sample []byte, pts int64, skip bool) ([]*codec.Picture, error) {
	p, err := f.decode(sample, skip)
	if err != nil || p == nil {
		return nil, err
	}
	p.PTS = pts
	return []*codec.Picture{p}, nil
}

func (f *frames) Flush() []*codec.Picture {
	if f.reset != nil {
		f.reset()
	}
	return nil
}

func damaged(err error) error { return fmt.Errorf("%w: %w", codec.ErrDamaged, err) }

// most is how many samples a picture may have; a header can claim any size.
const most = 1 << 26

// JPEG makes a decoder of Motion JPEG.
func JPEG([]byte) (codec.Video, error) {
	return &frames{decode: func(d []byte, skip bool) (*codec.Picture, error) {
		if skip {
			return nil, nil
		}
		// Anything before the picture is its container's.
		if k := bytes.Index(d, []byte{0xff, 0xd8, 0xff}); k > 0 {
			d = d[k:]
		}
		if bare(d) {
			d = slices.Concat(d[:2], usualTables, d[2:])
		}
		c, err := jpeg.DecodeConfig(bytes.NewReader(d))
		if err != nil {
			return nil, damaged(err)
		}
		if c.Width*c.Height > most {
			return nil, codec.ErrDamaged
		}
		// Capture cards store the two fields of an interlaced frame as two pictures. Only the
		// first is shown: they are of different moments.
		m, err := jpeg.Decode(bytes.NewReader(d))
		if err != nil {
			return nil, damaged(err)
		}
		return fromImage(m), nil
	}}, nil
}

// bare is whether a picture is without its code tables, as cameras write them.
func bare(d []byte) bool {
	for i := 2; i+4 <= len(d) && d[i] == 0xff; {
		switch d[i+1] {
		case 0xc4:
			return false
		case 0xda:
			return true
		}
		i += 2 + int(d[i+2])<<8 + int(d[i+3])
	}
	return false
}

// usualTables are the standard's example tables, which bare pictures are coded with. Go's
// encoder always writes the same ones.
var usualTables = func() []byte {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, image.NewYCbCr(image.Rect(0, 0, 8, 8), image.YCbCrSubsampleRatio420), nil)
	d := b.Bytes()
	k := bytes.Index(d, []byte{0xff, 0xc4})
	return d[k:][:2+int(d[k+2])<<8+int(d[k+3])]
}()

// PNG makes a decoder of PNG frames.
func PNG([]byte) (codec.Video, error) {
	return &frames{decode: func(d []byte, skip bool) (*codec.Picture, error) {
		if skip {
			return nil, nil
		}
		c, err := png.DecodeConfig(bytes.NewReader(d))
		if err != nil {
			return nil, damaged(err)
		}
		if c.Width*c.Height > most {
			return nil, codec.ErrDamaged
		}
		m, err := png.Decode(bytes.NewReader(d))
		if err != nil {
			return nil, damaged(err)
		}
		return fromImage(m), nil
	}}, nil
}

// GIF makes a decoder of an animation. config is the file up to its first picture; a
// sample is a picture with the block of settings ahead of it.
func GIF(config []byte) (codec.Video, error) {
	if len(config) < 13 {
		return nil, codec.ErrDamaged
	}
	w, h := int(binary.LittleEndian.Uint16(config[6:])), int(binary.LittleEndian.Uint16(config[8:]))
	if w == 0 || h == 0 || w*h > most {
		return nil, codec.ErrDamaged
	}
	var screen, before *image.RGBA
	// What becomes of the last picture before the next is drawn.
	var gone byte
	var area image.Rectangle
	reset := func() {
		// Browsers show what is transparent on the page, which is most often white.
		screen = image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(screen, screen.Rect, image.White, image.Point{}, draw.Src)
		gone, area = 0, image.Rectangle{}
	}
	reset()
	return &frames{reset: reset, decode: func(d []byte, skip bool) (*codec.Picture, error) {
		// Each picture is read as a GIF of its own.
		all, err := gif.DecodeAll(bytes.NewReader(slices.Concat(config, d, []byte{0x3b})))
		if err != nil || len(all.Image) == 0 {
			return nil, damaged(fmt.Errorf("GIF: %w", err))
		}
		switch gone {
		case gif.DisposalBackground:
			draw.Draw(screen, area, image.White, image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			copy(screen.Pix, before.Pix)
		}
		m := all.Image[0]
		if gone, area = all.Disposal[0], m.Rect; gone == gif.DisposalPrevious {
			if before == nil {
				before = image.NewRGBA(screen.Rect)
			}
			copy(before.Pix, screen.Pix)
		}
		draw.Draw(screen, m.Rect, m, m.Rect.Min, draw.Over)
		if skip {
			return nil, nil
		}
		return fromImage(screen), nil
	}}, nil
}

// blank is a picture to fill in, whose samples span 0 to 255 as JPEG's do.
func blank(w, h int) *codec.Picture {
	cw, ch := (w+1)/2, (h+1)/2
	all := make([]byte, w*h+2*cw*ch)
	return &codec.Picture{Y: all[:w*h], U: all[w*h:][:cw*ch], V: all[w*h+cw*ch:], StrideY: w, StrideC: cw,
		Width: w, Height: h, Matrix: 6, Transfer: 2, Primaries: 2, Full: true, Centred: true}
}

func fromImage(m image.Image) *codec.Picture {
	r := m.Bounds()
	w, h := r.Dx(), r.Dy()
	switch m := m.(type) {
	case *image.YCbCr:
		if m.SubsampleRatio == image.YCbCrSubsampleRatio420 {
			return &codec.Picture{Y: m.Y, U: m.Cb, V: m.Cr, StrideY: m.YStride, StrideC: m.CStride, Width: w, Height: h,
				Matrix: 6, Transfer: 2, Primaries: 2, Full: true, Centred: true}
		}
		p := blank(w, h)
		for y := range h {
			copy(p.Y[y*w:][:w], m.Y[y*m.YStride:])
		}
		for y := range (h + 1) / 2 {
			for x := range (w + 1) / 2 {
				u, v := 0, 0
				for i := range 4 {
					at := m.COffset(min(2*x+i&1, w-1), min(2*y+i>>1, h-1))
					u, v = u+int(m.Cb[at]), v+int(m.Cr[at])
				}
				p.U[y*p.StrideC+x], p.V[y*p.StrideC+x] = byte((u+2)>>2), byte((v+2)>>2)
			}
		}
		return p
	case *image.Gray:
		p := blank(w, h)
		for y := range h {
			copy(p.Y[y*w:][:w], m.Pix[y*m.Stride:])
		}
		for i := range p.U {
			p.U[i], p.V[i] = 128, 128
		}
		return p
	case *image.RGBA:
		return fromRGB(w, h, func(x, y int) (r, g, b byte) {
			d := m.Pix[y*m.Stride+4*x:][:3]
			return d[0], d[1], d[2]
		})
	}
	return fromRGB(w, h, func(x, y int) (byte, byte, byte) {
		c := color.NRGBAModel.Convert(m.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA)
		return c.R, c.G, c.B
	})
}

// fromRGB makes a picture of colors, each pixel with its own: such video is mostly of screens,
// where thin colored letters would lose theirs.
func fromRGB(w, h int, at func(x, y int) (r, g, b byte)) *codec.Picture {
	all := make([]byte, 3*w*h)
	p := &codec.Picture{Y: all[:w*h], U: all[w*h:][:w*h], V: all[2*w*h:], StrideY: w, StrideC: w,
		Width: w, Height: h, Matrix: 6, Transfer: 2, Primaries: 2, Full: true, Whole: true}
	for y := range h {
		for x := range w {
			i := y*w + x
			p.Y[i], p.U[i], p.V[i] = color.RGBToYCbCr(at(x, y))
		}
	}
	return p
}

// Raw makes a decoder of uncompressed frames. config is container's rawConfig: the layout's
// four letters, the size, the bits of a pixel, whether rows run from the bottom up, and the
// palette.
func Raw(config []byte) (codec.Video, error) {
	if len(config) < 14 {
		return nil, codec.ErrDamaged
	}
	layout := string(config[:4])
	w, h := int(binary.LittleEndian.Uint32(config[4:])), int(binary.LittleEndian.Uint32(config[8:]))
	bits, up, palette := int(config[12]), config[13] != 0, config[14:]
	if w <= 0 || h <= 0 || w > 1<<15 || h > 1<<15 || w*h > most {
		return nil, codec.ErrDamaged
	}
	cw, ch := (w+1)/2, (h+1)/2
	size := 0
	var read func(d []byte) *codec.Picture
	planes := func(u, v, step int) func(d []byte) *codec.Picture {
		return func(d []byte) *codec.Picture {
			p := blank(w, h)
			p.Full, p.Centred, p.Matrix = false, false, 2
			copy(p.Y, d[:w*h])
			for i := range p.U {
				p.U[i], p.V[i] = d[w*h+u+i*step], d[w*h+v+i*step]
			}
			return p
		}
	}
	packed := func(l0, l1, u, v int) func(d []byte) *codec.Picture {
		return func(d []byte) *codec.Picture {
			p := blank(w, h)
			p.Full, p.Centred, p.Matrix = false, false, 2
			for y := range h {
				row := d[y*cw*4:][:cw*4]
				for x := range w {
					p.Y[y*w+x] = row[x/2*4+[2]int{l0, l1}[x&1]]
				}
				if y&1 == 0 {
					below := d[min(y+1, h-1)*cw*4:][:cw*4]
					for x := range cw {
						p.U[y/2*cw+x] = byte((int(row[4*x+u]) + int(below[4*x+u]) + 1) / 2)
						p.V[y/2*cw+x] = byte((int(row[4*x+v]) + int(below[4*x+v]) + 1) / 2)
					}
				}
			}
			return p
		}
	}
	switch layout {
	case "I420", "IYUV":
		size, read = w*h+2*cw*ch, planes(0, cw*ch, 1)
	case "YV12":
		size, read = w*h+2*cw*ch, planes(cw*ch, 0, 1)
	case "NV12":
		size, read = w*h+2*cw*ch, planes(0, 1, 2)
	case "YUY2", "YUYV", "yuvs", "yuv2":
		size, read = 4*cw*h, packed(0, 2, 1, 3)
	case "UYVY", "HDYC", "2VUY", "2vuy", "2Vuy":
		size, read = 4*cw*h, packed(1, 3, 0, 2)
	case "Y800", "Y8  ", "GREY":
		size = w * h
		read = func(d []byte) *codec.Picture {
			return fromImage(&image.Gray{Pix: d, Stride: w, Rect: image.Rect(0, 0, w, h)})
		}
	default:
		// Windows's rows are blue first and filled up to whole fours of bytes; QuickTime's
		// "raw " is red first and filled up to pairs.
		stride := (w*bits + 31) / 32 * 4
		order := [3]int{2, 1, 0}
		if layout == "raw " {
			if stride, order = (w*bits+15)/16*2, [3]int{0, 1, 2}; bits == 32 {
				order = [3]int{1, 2, 3}
			}
		}
		if layout == "BGRA" {
			bits, stride = 32, w*4
		}
		size = stride * h
		var pixel func(row []byte, x int) (r, g, b byte)
		switch bits {
		case 24, 32:
			n := bits / 8
			pixel = func(row []byte, x int) (r, g, b byte) {
				d := row[x*n:][:n]
				return d[order[0]], d[order[1]], d[order[2]]
			}
		case 16:
			pixel = func(row []byte, x int) (r, g, b byte) {
				v := int(row[2*x]) | int(row[2*x+1])<<8
				return byte(v >> 10 & 31 * 255 / 31), byte(v >> 5 & 31 * 255 / 31), byte(v & 31 * 255 / 31)
			}
		case 1, 4, 8:
			per := 8 / bits
			pixel = func(row []byte, x int) (r, g, b byte) {
				i := int(row[x/per]) >> ((per - 1 - x%per) * bits) & (1<<bits - 1)
				if 4*i+3 > len(palette) {
					return 0, 0, 0
				}
				return palette[4*i+2], palette[4*i+1], palette[4*i]
			}
		default:
			return nil, fmt.Errorf("uncompressed video of %d bits: %w", bits, codec.ErrUnsupported)
		}
		read = func(d []byte) *codec.Picture {
			return fromRGB(w, h, func(x, y int) (byte, byte, byte) {
				if up {
					y = h - 1 - y
				}
				return pixel(d[y*stride:][:stride], x)
			})
		}
	}
	return &frames{decode: func(d []byte, skip bool) (*codec.Picture, error) {
		if skip {
			return nil, nil
		}
		if len(d) < size {
			return nil, codec.ErrDamaged
		}
		return read(d), nil
	}}, nil
}
