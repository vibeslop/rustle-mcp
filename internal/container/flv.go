package container

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

// Flash Video, which OBS and other recorders write: a chain of tags, each a picture or a
// packet of sound with its time in milliseconds.

func openFLV(ctx context.Context, f *File, head []byte) (bool, error) {
	if string(head[:3]) != "FLV" || head[3] != 1 {
		return false, nil
	}
	size := f.reader.Size()
	b := &buffered{ctx: ctx, r: f.reader, ahead: 4096}
	if _, local := f.reader.(*Disk); !local {
		b.ahead = 256 << 10
	}
	video, audio := &Track{Aspect: [2]int{1, 1}}, &Track{Kind: Audio}
	rate, wide, high := 0.0, 0.0, 0.0
	u24 := func(d []byte) int { return int(d[0])<<16 | int(d[1])<<8 | int(d[2]) }
	for at := int64(binary.BigEndian.Uint32(head[5:])) + 4; at+11 < size; {
		h := b.view(at, 32)
		if len(h) < 13 {
			break
		}
		length := int64(u24(h[1:]))
		from, to := at+11, at+11+length
		if to > size {
			break // still being written, or cut off
		}
		ms := float64(int32(uint32(h[7])<<24 | uint32(u24(h[4:]))))
		d := h[11:]
		add := func(t *Track, header int64, ms float64, key bool) {
			if from+header < to {
				t.samples = append(t.samples, Sample{At: ms / 1000, Offset: from + header, Size: int32(to - from - header), Key: key})
			}
		}
		config := func(t *Track, header int64) {
			if from+header < to && t.Config == nil {
				t.Config = bytes.Clone(b.view(from+header, int(to-from-header)))
			}
		}
		switch h[0] & 31 {
		case 8:
			if length < 2 {
				break
			}
			t := audio
			if t.Codec == "" {
				t.Rate, t.Channels = 5512<<(d[0]>>2&3), 1+int(d[0]&1)
				switch d[0] >> 4 {
				case 10:
					t.Codec = "aac"
				case 2, 14:
					t.Codec = "mp3"
				case 0, 3:
					t.Codec, t.PCM = "pcm", PCM{Bits: 8 + 8*int(d[0]>>1&1), Unsigned: d[0]&2 == 0}
				case 7, 8:
					t.Codec, t.PCM, t.Rate = "pcm", PCM{Bits: 8, Law: "au"[d[0]>>4-7]}, 8000
				case 9: // Enhanced FLV names its codec in four letters.
					name := string(d[1:5])
					switch name {
					case "mp4a":
						t.Codec = "aac"
					case "Opus":
						t.Codec, t.Rate = "opus", 48000
					case "fLaC":
						t.Codec = "flac"
					case ".mp3":
						t.Codec = "mp3"
					default:
						t.Codec = name
					}
				case 1:
					t.Codec = "ADPCM"
				case 11:
					t.Codec = "Speex"
				default:
					t.Codec = "Nellymoser"
				}
			}
			switch d[0] >> 4 {
			case 10:
				if d[1] == 0 {
					config(t, 2)
				} else {
					add(t, 2, ms, true)
				}
			case 9:
				if d[0]&15 == 0 {
					config(t, 5)
				} else if d[0]&15 == 1 {
					add(t, 5, ms, true)
				}
			default:
				add(t, 1, ms, true)
			}
		case 9:
			if length < 5 {
				break
			}
			t := video
			key := d[0]>>4&7 == 1
			if d[0]&0x80 != 0 {
				if t.Codec == "" {
					t.fourCC(string(d[1:5]), nil)
				}
				late := 0
				switch header := int64(5); d[0] & 15 {
				case 0:
					config(t, 5)
				case 1:
					if t.Codec == "h264" || t.Codec == "hevc" {
						late, header = u24(d[5:])<<8>>8, 8
					}
					add(t, header, ms+float64(int32(late<<8)>>8), key)
				case 3:
					add(t, header, ms, key)
				}
				break
			}
			if t.Codec == "" {
				switch d[0] & 15 {
				case 7:
					t.Codec = "h264"
				case 12:
					t.Codec = "hevc"
				case 2:
					t.Codec = "flv1"
				case 4, 5:
					t.Codec = "VP6"
				default:
					t.Codec = "Flash screen video"
				}
			}
			if c := d[0] & 15; c != 7 && c != 12 {
				add(t, 1, ms, key)
			} else if d[1] == 0 {
				config(t, 5)
			} else if d[1] == 1 {
				add(t, 5, ms+float64(int32(u24(d[2:])<<8)>>8), key)
			}
		case 18:
			meta := b.view(from, int(min(length, 64<<10)))
			rate, wide, high = amf(meta, "framerate"), amf(meta, "width"), amf(meta, "height")
		}
		at = to + 4
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for _, t := range []*Track{video, audio} {
		if t.Codec == "" || len(t.samples) == 0 {
			continue
		}
		if t.Codec == "aac" && len(t.Config) >= 2 {
			// The tag's own rate is 44100 whatever the sound's is.
			v := int(t.Config[0])<<8 | int(t.Config[1])
			if i := v >> 7 & 15; i < len(aacRates) {
				t.Rate = aacRates[i]
			}
			t.Channels = v >> 3 & 15
		}
		t.index()
		if n := len(t.samples); t.Kind == Video && n > 1 {
			t.Width, t.Height = int(wide), int(high)
			average := float64(n-1) / max(1e-3, t.End-t.Start)
			if t.FPS = average; rate > 0 && math.Abs(rate-average) < average/20 {
				t.FPS = rate
			}
			t.Peak = t.FPS
			// Times in whole milliseconds put 30 fps at 33 or 34 ms apart.
			if s := shortest(t.samples); s > 0 && 1/(s+0.001) > 2*average {
				t.Peak = 1 / (s + 0.001)
			}
			t.End += 1 / t.FPS
		} else {
			t.End += packetSeconds(t)
		}
		f.Tracks = append(f.Tracks, t)
	}
	if len(f.Tracks) == 0 {
		return false, fmt.Errorf("%w: a Flash video without pictures or sound", ErrDamaged)
	}
	f.align()
	for _, t := range f.Tracks {
		f.Duration = max(f.Duration, t.End)
	}
	f.format = indexed{f.reader}
	return true, nil
}

// amf finds a number by its name in Flash's metadata.
func amf(d []byte, name string) float64 {
	i := bytes.Index(d, append([]byte{0, byte(len(name))}, name...))
	if i < 0 {
		return 0
	}
	if d = d[i+2+len(name):]; len(d) < 9 || d[0] != 0 {
		return 0
	}
	return math.Float64frombits(binary.BigEndian.Uint64(d[1:]))
}
