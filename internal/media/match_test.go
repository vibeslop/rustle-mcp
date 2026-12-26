package media

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

func settings(t testing.TB) *rustle.Settings {
	s, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ff(t testing.TB, args ...string) []byte {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	out, err := exec.Command(ffmpeg, append([]string{"-v", "error"}, args...)...).Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			err = fmt.Errorf("%w: %s", err, e.Stderr)
		}
		t.Skipf("this ffmpeg can't: %v", err)
	}
	return out
}

// TestFramesOfEveryKind compares single frames of each kind of file with ffmpeg's.
func TestFramesOfEveryKind(t *testing.T) {
	for _, c := range []struct {
		name, args string
		// more is a second step, that copies the first file.
		more  string
		w, h  int
		least float64
	}{
		{"plain.mp4", "-c:v libx264", "", 320, 180, 40},
		{"index at end.mov", "-c:v libx264 -bf 3", "", 320, 180, 40},
		{"in pieces.mp4", "-c:v libx264 -movflags frag_keyframe+empty_moov", "", 320, 180, 40},
		{"hevc.mp4", "-c:v libx265 -x265-params log-level=error -tag:v hvc1", "", 320, 180, 40},
		{"ten bits.mkv", "-c:v libx265 -x265-params log-level=error -pix_fmt yuv420p10le", "", 320, 180, 40},
		{"vp8.webm", "-c:v libvpx -b:v 1M", "", 320, 180, 40},
		{"vp9.webm", "-c:v libvpx-vp9 -b:v 1M", "", 320, 180, 40},
		{"vp9.mp4", "-c:v libvpx-vp9 -b:v 1M", "", 320, 180, 40},
		{"stream.ts", "-c:v libx264", "", 320, 180, 40},
		{"camera.m2ts", "-c:v libx264", "", 320, 180, 40},
		{"upright.mp4", "-c:v libx264", "-display_rotation 90", 180, 320, 40},
		{"upside down.mp4", "-c:v libx264", "-display_rotation 180", 320, 180, 40},
		{"sideways.mov", "-c:v libx264", "-display_rotation 270", 180, 320, 40},
		{"cut.mp4", "-c:v libx264 -g 30", "-ss 1.3", 320, 180, 40},
		{"wide pixels.mp4", "-c:v libx264 -vf setsar=4/3", "", 427, 180, 36},
		{"wide pixels.mkv", "-c:v libx264 -vf setsar=4/3", "", 427, 180, 36},
		{"full range.mp4", "-c:v libx264 -vf scale=out_range=pc -color_range pc -pix_fmt yuvj420p", "", 320, 180, 40},
		{"tv colors.mp4", "-c:v libx264 -vf scale=out_color_matrix=bt601 -colorspace smpte170m", "", 320, 180, 40},
		{"av1.mp4", "-c:v libsvtav1", "", 320, 180, 40},
		{"av1.webm", "-c:v libsvtav1 -g 40 -pix_fmt yuv420p10le", "", 320, 180, 40},
		{"divx.avi", "-c:v mpeg4 -bf 2 -qscale:v 2", "", 320, 180, 40},
		{"divx, wide.avi", "-c:v mpeg4 -qscale:v 2 -vf setsar=4/3", "", 427, 180, 36},
		{"mpeg4.mp4", "-c:v mpeg4 -bf 2 -qscale:v 2", "", 320, 180, 40},
		{"h264.avi", "-c:v libx264 -bf 3", "", 320, 180, 40},
		{"h264.flv", "-c:v libx264 -bf 3", "", 320, 180, 40},
		{"ten bits.mp4", "-c:v libx264 -pix_fmt yuv420p10le", "", 320, 180, 40},
		{"4:2:2 camera.mov", "-c:v libx264 -pix_fmt yuv422p10le -flags +ildct+ilme", "", 320, 180, 40},
		{"4:4:4 screen.mkv", "-c:v libx264 -pix_fmt yuv444p -qp 0", "", 320, 180, 40},
		{"rgb screen.mkv", "-c:v libx264rgb -crf 10", "", 320, 180, 40},
		{"gray.mp4", "-c:v libx264 -pix_fmt gray", "", 320, 180, 40},
		{"broadcast.ts", "-c:v libx264 -flags +ildct+ilme", "", 320, 180, 40},
		{"edit.mov", "-c:v prores_ks -profile:v 2", "", 320, 180, 40},
		{"edit 4444.mkv", "-c:v prores_ks -profile:v 4 -pix_fmt yuv444p10le", "", 320, 180, 40},
		{"old flash.flv", "-c:v flv -qscale:v 2", "", 320, 180, 40},
		{"old.mpg", "-c:v mpeg1video -bf 2 -qscale:v 2", "", 320, 180, 40},
		{"dvd.vob", "-c:v mpeg2video -bf 2 -qscale:v 2 -vf setsar=4/3", "", 398, 180, 36},
		{"mpeg2.ts", "-c:v mpeg2video -bf 2 -qscale:v 2", "", 320, 180, 40},
		{"mpeg2.mkv", "-c:v mpeg2video -bf 2 -qscale:v 2", "", 320, 180, 40},
		{"camera.mov", "-c:v mjpeg -qscale:v 2 -pix_fmt yuvj422p", "", 320, 180, 36},
		{"screen.avi", "-c:v png", "", 320, 180, 36},
		{"raw.avi", "-c:v rawvideo", "", 320, 180, 40},
		{"raw rgb.avi", "-c:v rawvideo -pix_fmt bgr24", "", 320, 180, 36},
		{"raw 4:2:2.mov", "-c:v rawvideo -pix_fmt uyvy422", "", 320, 180, 40},
		{"hd colors.mkv", "-c:v libvpx-vp9 -b:v 1M -vf scale=out_color_matrix=bt709 -colorspace bt709", "", 320, 180, 40},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), c.name)
			source := []string{"-f", "lavfi", "-i", "mandelbrot=s=320x180:r=30:end_scale=0.01:end_pts=300,trim=duration=3,format=yuv420p"}
			made := path
			if c.more != "" {
				made = filepath.Join(filepath.Dir(path), "first"+filepath.Ext(path))
			}
			ff(t, append(append(source, strings.Fields(c.args)...), made)...)
			if c.more != "" {
				ff(t, append(strings.Fields(c.more), "-i", made, "-c", "copy", path)...)
			}
			info, err := Describe(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Width != c.w || info.Height != c.h {
				t.Fatalf("%dx%d, want %dx%d", info.Width, info.Height, c.w, c.h)
			}
			place := "left"
			if slices.Contains([]string{"old.mpg", "camera.mov", "old flash.flv"}, c.name) {
				place = "center"
			}
			for _, n := range []int{0, 17, 44} {
				w, h, turn := c.w, c.h, "null"
				switch c.more {
				case "-display_rotation 90":
					w, h, turn = h, w, "transpose=cclock"
				case "-display_rotation 180":
					turn = "hflip,vflip"
				case "-display_rotation 270":
					w, h, turn = h, w, "transpose=clock"
				}
				want := ff(t, "-noautorotate", "-i", path, "-vf", fmt.Sprintf(`select=eq(n\,%d),scale=%d:%d:flags=lanczos+accurate_rnd+full_chroma_int+full_chroma_inp:in_chroma_loc=%s,format=rgb24,%s`, n, w, h, place, turn), "-frames:v", "1", "-f", "rawvideo", "-")
				got, err := FrameAt(ctx, &Input{Input: path, Native: [2]int{c.w, c.h}, FPS: 30}, float64(n)/30, [2]int{c.w, c.h}, nil, settings(t))
				if err != nil {
					t.Fatal(err)
				}
				if len(got.RGB) != len(want) {
					t.Fatalf("%d bytes, want %d", len(got.RGB), len(want))
				}
				sum := 0.0
				for i := range want {
					d := float64(got.RGB[i]) - float64(want[i])
					sum += d * d
				}
				db := 10 * math.Log10(255*255/(sum/float64(len(want))+1e-9))
				if t.Logf("frame %d: %.1f dB", n, db); db < c.least {
					t.Errorf("frame %d: %.1f dB from ffmpeg's", n, db)
				}
			}
		})
	}
}

// TestSoundOfEveryKind compares the sound of each kind of file, from its beginning and from
// inside, with what ffmpeg makes of it: samples and their times.
func TestSoundOfEveryKind(t *testing.T) {
	// Tones that come and go, so that sound at the wrong time shows.
	const tones = "aevalsrc='0.3*sin(2*PI*440*t)*(1+sin(2*PI*3*t))/2+0.2*sin(2*PI*1370*t)*(1+sin(2*PI*1.7*t))/2+0.1*sin(2*PI*(200+400*t)*t)':s=48000:d=5"
	for _, c := range []struct {
		name, args string
		least      float64
	}{
		{"aac.m4a", "-c:a aac -b:a 192k", 40},
		{"aac stereo.mp4", "-ac 2 -c:a aac -b:a 192k", 40},
		// The new rate's samples fall between those of these.
		{"aac 44.mp4", "-ar 44100 -c:a aac -b:a 192k", 18},
		{"bare.aac", "-c:a aac -b:a 192k", 40},
		{"aac.ts", "-c:a aac -b:a 192k", 40},
		{"television.ts", "-c:a aac -b:a 192k -mpegts_flags latm", 40},
		{"opus.ts", "-c:a libopus -b:a 96k", 40},
		{"stereo.ts", "-ac 2 -c:a libopus -b:a 128k", 40},
		{"opus.webm", "-c:a libopus -b:a 96k", 40},
		{"opus.opus", "-c:a libopus -b:a 96k", 40},
		{"opus.mp4", "-c:a libopus -b:a 96k", 40},
		{"speech.opus", "-c:a libopus -b:a 24k -application voip", 40},
		{"vorbis.ogg", "-ac 2 -c:a vorbis -strict -2", 40},
		{"vorbis.webm", "-ac 2 -c:a vorbis -strict -2", 12},
		{"mp3.mp3", "-c:a libmp3lame -b:a 128k", 40},
		{"varying.mp3", "-ac 2 -c:a libmp3lame -q:a 3", 40},
		{"mp3.mkv", "-c:a libmp3lame -b:a 128k", 40},
		{"low.mp3", "-ar 22050 -c:a libmp3lame -b:a 64k", 12},
		{"mp2.mp2", "-c:a mp2 -b:a 192k", 40},
		{"mp2.ts", "-c:a mp2 -b:a 192k", 40},
		{"mp2.mpg", "-c:a mp2 -b:a 192k", 40},
		{"dolby.ac3", "-c:a ac3 -b:a 192k", 25},
		{"dolby.eac3", "-c:a eac3 -b:a 192k", 25},
		{"dolby.mp4", "-c:a ac3 -b:a 192k", 25},
		{"dolby plus.mp4", "-c:a eac3 -b:a 192k", 25},
		{"dolby.ts", "-c:a ac3 -b:a 192k", 25},
		{"dolby.mpg", "-c:a ac3 -b:a 192k", 25},
		{"dolby.avi", "-c:a ac3 -b:a 192k", 25},
		{"dolby.mkv", "-c:a eac3 -b:a 192k", 25},
		{"apple.m4a", "-c:a alac", 40},
		{"apple.mov", "-c:a alac", 40},
		{"apple.mkv", "-c:a alac", 40},
		{"apple.caf", "-c:a alac", 40},
		{"pcm.caf", "-c:a pcm_s16le", 40},
		{"big.caf", "-c:a pcm_s24be", 40},
		{"old.au", "-c:a pcm_mulaw", 40},
		{"new.au", "-c:a pcm_s16be", 40},
		{"flac.flac", "-c:a flac", 40},
		{"flac.mkv", "-ar 44100 -c:a flac", 12},
		{"pcm.wav", "-c:a pcm_s16le", 40},
		{"pcm.mov", "-c:a pcm_s24le", 40},
		{"float.wav", "-c:a pcm_f32le", 40},
		{"phone.wav", "-ar 8000 -c:a pcm_mulaw", 30},
		{"old.aiff", "-c:a pcm_s16be", 40},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), c.name)
			ff(t, append(append([]string{"-f", "lavfi", "-i", tones}, strings.Fields(c.args)...), path)...)
			from := []string{"-i", path}
			if strings.Contains(c.args, "libopus") { // ffmpeg's own is off when speech begins.
				from = append([]string{"-c:a", "libopus"}, from...)
			}
			raw := ff(t, append(from, "-af", "pan=mono|c0=c0,aresample=16000:async=1:first_pts=0:filter_size=64", "-f", "f32le", "-")...)
			want := make([]float32, len(raw)/4)
			for i := range want {
				want[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
			}
			for _, span := range [][2]float64{{0, 3}, {2.5, 4.5}, {3.21, 3.71}} {
				pcm, err := DecodePCM(context.Background(), path, span[0], span[1], settings(t), PCMOptions{Rate: 16000, Mono: true})
				if err != nil {
					t.Fatal(err)
				}
				got, want := pcm.Channels[0], want[int(span[0]*16000):]
				if n := int((span[1] - span[0]) * 16000); len(got) < n-1 || len(got) > n+1 {
					t.Errorf("%v: %d samples, want %d", span, len(got), n)
				}
				// How close they are, with ours moved by some samples.
				near := func(late int) float64 {
					noise, signal := 0.0, 0.0
					for i := 2000; i < min(len(got), len(want))-2000; i++ {
						d := float64(got[i+late]) - float64(want[i])
						noise, signal = noise+d*d, signal+float64(want[i])*float64(want[i])
					}
					return 10 * math.Log10(signal/(noise+1e-12))
				}
				db, best := near(0), 0
				if db < c.least {
					for late := -2000; late <= 2000; late++ {
						if d := near(late); d > db {
							db, best = d, late
						}
					}
				}
				// Matroska rounds times to a millisecond.
				if t.Logf("%v: %.1f dB, %d samples late", span, db, best); db < c.least || best < -17 || best > 17 {
					t.Errorf("%v: %.1f dB from ffmpeg's, %d samples late", span, db, best)
				}
			}
		})
	}
}
