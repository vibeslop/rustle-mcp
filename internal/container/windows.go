package container

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
)

// Windows describes tracks with two structures, BITMAPINFOHEADER and WAVEFORMATEX, which AVI
// and WAV files hold and Matroska keeps for codecs that came from there.

// picture reads a BITMAPINFOHEADER and what follows it.
func (t *Track) picture(d []byte) error {
	if len(d) < 40 {
		return fmt.Errorf("%w: a video header is cut short", ErrDamaged)
	}
	u32 := binary.LittleEndian.Uint32
	t.Width, t.Height = int(int32(u32(d[4:]))), int(int32(u32(d[8:])))
	bits := int(binary.LittleEndian.Uint16(d[14:]))
	// Uncompressed rows run from the bottom up unless the height is negative.
	up := t.Height > 0
	t.Height = max(t.Height, -t.Height)
	size := min(len(d), max(40, int(u32(d))))
	if size == 40 {
		size = len(d)
	}
	t.fourCC(string(d[16:20]), d[40:size])
	if t.Codec == "raw" {
		t.Config = rawConfig(string(d[16:20]), t.Width, t.Height, bits, up, d[40:size])
	}
	return nil
}

// rawConfig describes uncompressed pictures to their decoder: the layout, the size, the bits
// of a pixel, whether rows run from the bottom up, and the palette.
func rawConfig(layout string, width, height, bits int, up bool, palette []byte) []byte {
	c := make([]byte, 14, 14+len(palette))
	copy(c, layout)
	binary.LittleEndian.PutUint32(c[4:], uint32(width))
	binary.LittleEndian.PutUint32(c[8:], uint32(height))
	c[12] = byte(bits)
	if up {
		c[13] = 1
	}
	return append(c, palette...)
}

// fourCC names the codec of four letters, and takes what its decoder starts from.
func (t *Track) fourCC(name string, extra []byte) {
	switch strings.ToUpper(name) {
	case "H264", "X264", "AVC1", "DAVC", "VSSH":
		t.Codec = "h264"
		if len(extra) > 6 && extra[0] == 1 {
			t.Config = extra
		}
	case "HEVC", "H265", "HVC1", "HEV1", "X265":
		t.Codec = "hevc"
		if len(extra) > 22 && extra[0] == 1 {
			t.Config = extra
		}
	case "VP80":
		t.Codec = "vp8"
	case "VP90":
		t.Codec = "vp9"
	case "AV01":
		t.Codec = "av1"
	case "MJPG", "AVRN", "LJPG", "JPEG", "MJPA", "DMB1", "IJPG", "JPGL":
		t.Codec = "mjpeg"
	case "MPNG", "PNG1", "PNG ":
		t.Codec = "png"
	case "XVID", "DIVX", "DX50", "FMP4", "MP4V", "3IV2", "RMP4", "SEDG", "WV1F", "MP4S", "M4S2", "BLZ0", "SMP4", "UMP4", "HDX4", "GEOX", "GEOV":
		t.Codec, t.Config = "mpeg4", extra
	case "MPG2", "MPEG", "MPG1", "MP2V", "HDV1", "HDV2", "HDV3":
		t.Codec = "mpeg2video"
	case "H263", "S263", "U263", "X263":
		t.Codec = "h263"
	case "\x00\x00\x00\x00", "RAW ", "DIB ", "RGB ", "\x03\x00\x00\x00", "BGR\x18", "BGRA",
		"I420", "IYUV", "YV12", "NV12", "YUY2", "YUYV", "UYVY", "HDYC", "2VUY", "Y800", "Y8  ", "GREY":
		t.Codec = "raw"
	default:
		t.Codec = strings.TrimSpace(name)
	}
}

// wave reads a WAVEFORMATEX. align is the bytes of a sample in every channel, or how many a
// block of compressed sound has, and speed the bytes a second.
func (t *Track) wave(d []byte, order binary.ByteOrder) (align, speed int, err error) {
	if len(d) < 14 {
		return 0, 0, fmt.Errorf("%w: a sound header is cut short", ErrDamaged)
	}
	format := order.Uint16(d)
	// An extensible header names the real format further on.
	if format == 0xfffe && len(d) >= 26 {
		format = order.Uint16(d[24:])
	}
	t.Channels, t.Rate = int(order.Uint16(d[2:])), int(order.Uint32(d[4:]))
	align, speed = int(order.Uint16(d[12:])), int(order.Uint32(d[8:]))
	bits := 0
	if len(d) >= 16 {
		bits = int(order.Uint16(d[14:]))
	}
	var extra []byte
	if len(d) >= 18 {
		extra = bytes.Clone(d[18:min(len(d), 18+int(order.Uint16(d[16:])))])
	}
	switch format {
	case 1:
		t.Codec, t.PCM = "pcm", PCM{Bits: bits, Unsigned: bits == 8}
	case 3:
		t.Codec, t.PCM = "pcm", PCM{Bits: bits, Float: true}
	case 6:
		t.Codec, t.PCM = "pcm", PCM{Bits: 8, Law: 'a'}
	case 7:
		t.Codec, t.PCM = "pcm", PCM{Bits: 8, Law: 'u'}
	case 0x50, 0x55:
		t.Codec, t.Stream = "mp3", true
	case 0xff, 0x706d, 0x4143, 0xa106:
		t.Codec, t.Config = "aac", extra
		if len(extra) == 0 {
			t.Config = aacConfig(t.Rate, t.Channels)
		}
	case 0x1600:
		t.Codec, t.Stream = "aac", true
	case 0x2000:
		t.Codec, t.Stream = "ac-3", true
	case 0x2001:
		t.Codec = "DTS"
	case 0x160, 0x161, 0x162, 0x163:
		t.Codec = "Windows Media Audio"
	case 0x6771, 0x674f, 0x6750:
		t.Codec = "Vorbis in AVI"
	case 0xf1ac:
		t.Codec, t.Config = "flac", extra
	case 2, 0x11:
		t.Codec = "ADPCM"
	default:
		t.Codec = fmt.Sprintf("Windows sound format %#x", format)
	}
	return align, speed, nil
}
