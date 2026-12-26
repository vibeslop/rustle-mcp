package container

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The files are generated with ffmpeg, and what this package says of them is compared with
// what ffprobe says. Without ffmpeg these tests are skipped.

const (
	picture = "testsrc2=size=320x180:rate=30:duration=6"
	tone    = "sine=frequency=440:sample_rate=48000:duration=6"
)

var kinds = []struct {
	name string
	args string
	// loose files are described approximately by one side or the other.
	loose bool
}{
	{"plain.mp4", "-c:v libx264 -g 45 -c:a aac", false},
	{"open.mov", "-c:v libx264 -g 45 -x264-params open-gop=1 -c:a pcm_s16le", false},
	{"fragments.mp4", "-c:v libx264 -g 45 -c:a aac -movflags frag_keyframe+empty_moov+default_base_moof", false},
	{"hevc.mp4", "-c:v libx265 -x265-params log-level=error:keyint=45 -tag:v hvc1 -c:a aac", false},
	{"vp9.webm", "-c:v libvpx-vp9 -deadline realtime -cpu-used 8 -g 45 -c:a libopus", false},
	{"vp8.webm", "-c:v libvpx -deadline realtime -g 45 -c:a vorbis -strict -2 -ac 2", false},
	{"h264.mkv", "-c:v libx264 -g 45 -c:a flac", false},
	{"live.webm", "-c:v libvpx -deadline realtime -g 45 -c:a libopus -live 1", false},
	{"stream.ts", "-c:v libx264 -g 45 -c:a aac", false},
	{"stream.m2ts", "-c:v libx264 -g 45 -c:a ac3", false},
	{"sound.m4a", "-vn -c:a aac", false},
	{"sound.wav", "-vn -c:a pcm_s24le", true},
	{"sound.aiff", "-vn -c:a pcm_s16be", true},
	{"sound.flac", "-vn -c:a flac", false},
	{"sound.opus", "-vn -c:a libopus", false},
	{"sound.ogg", "-vn -c:a vorbis -strict -2 -ac 2", true},
	{"sound.aac", "-vn -c:a aac", true},
	{"sound.mp3", "-vn -c:a libmp3lame", true},
	{"vbr.mp3", "-vn -c:a libmp3lame -q:a 4", true},
}

type probed struct {
	Streams []struct {
		Index         int    `json:"index"`
		CodecType     string `json:"codec_type"`
		CodecName     string `json:"codec_name"`
		Width, Height int
		SampleRate    string `json:"sample_rate"`
		Channels      int
		AvgFrameRate  string `json:"avg_frame_rate"`
	}
	Packets []struct {
		StreamIndex int    `json:"stream_index"`
		PtsTime     string `json:"pts_time"`
		Size, Flags string
	}
	Format struct {
		Duration  string
		StartTime string `json:"start_time"`
	}
}

func generate(t testing.TB, name, args string) string {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg to make the files")
	}
	path := filepath.Join(t.TempDir(), name)
	command := append([]string{"-v", "error", "-f", "lavfi", "-i", picture, "-f", "lavfi", "-i", tone}, strings.Fields(args)...)
	if out, err := exec.Command("ffmpeg", append(command, "-shortest", path)...).CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg can't make %s: %s", name, out)
	}
	return path
}

func number(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }

func TestFiles(t *testing.T) {
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			path := generate(t, k.name, k.args)
			out, err := exec.Command("ffprobe", "-v", "error", "-of", "json", "-show_streams", "-show_format", "-show_packets", path).Output()
			if err != nil {
				t.Fatal(err)
			}
			var want probed
			if err := json.Unmarshal(out, &want); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			disk, _ := NewDisk(path)
			f, err := Open(ctx, disk)
			if err != nil {
				t.Fatal(err)
			}
			// ffprobe guesses the length of a bare AAC stream, and gives none for a live WebM.
			if d := number(want.Format.Duration); d > 0 && k.name != "sound.aac" && math.Abs(f.Duration-d) > 0.08 {
				t.Errorf("duration %.3f, want %.3f", f.Duration, d)
			}
			if len(f.Tracks) != len(want.Streams) {
				t.Fatalf("%d tracks, want %d", len(f.Tracks), len(want.Streams))
			}
			start := number(want.Format.StartTime)
			for i, s := range want.Streams {
				track := f.Tracks[i]
				if s.CodecName != track.Codec && !(strings.HasPrefix(s.CodecName, "pcm") && track.Codec == "pcm") && !(s.CodecName == "ac3" && track.Codec == "ac-3") {
					t.Errorf("codec %s, want %s", track.Codec, s.CodecName)
				}
				// A transport stream says the size only inside the pictures.
				if k.name[:6] == "stream" {
					s.Width, s.Height, s.Channels = 0, 0, track.Channels
				}
				if track.Width != s.Width || track.Height != s.Height || (track.Kind == Audio && (track.Channels != s.Channels && track.Channels != 0)) {
					t.Errorf("%dx%d %d channels, want %dx%d %d", track.Width, track.Height, track.Channels, s.Width, s.Height, s.Channels)
				}
				if track.Kind == Video && math.Abs(track.FPS-30) > 0.2 {
					t.Errorf("%.2f fps, want 30", track.FPS)
				}
				samples, err := f.Span(ctx, track, -10, 1000)
				if err != nil {
					t.Fatal(err)
				}
				data, err := f.Load(ctx, track, samples)
				if err != nil {
					t.Fatal(err)
				}
				var times []float64
				keys, bytes := 0, 0
				for _, p := range want.Packets {
					if p.StreamIndex == s.Index {
						times = append(times, number(p.PtsTime)-start)
						bytes += int(number(p.Size))
						if p.Flags[0] == 'K' {
							keys++
						}
					}
				}
				got := 0
				for _, d := range data {
					got += len(d)
				}
				if k.loose || track.Stream || track.Codec == "pcm" {
					if math.Abs(float64(got-bytes)) > 1024 {
						t.Errorf("track %d: %d bytes, want %d", i, got, bytes)
					}
					continue
				}
				if len(samples) != len(times) || got != bytes {
					t.Fatalf("track %d: %d samples of %d bytes, want %d of %d", i, len(samples), got, len(times), bytes)
				}
				for j, s := range samples {
					if math.Abs(s.At-times[j]) > 0.0021 {
						t.Fatalf("track %d: sample %d is shown at %.4f, want %.4f", i, j, s.At, times[j])
					}
					if s.Key {
						keys--
					}
				}
				if keys != 0 {
					t.Errorf("track %d: %d keyframes missing", i, keys)
				}
			}
		})
	}
}

// TestSpan checks that a span holds what is needed for a time and little more.
func TestSpan(t *testing.T) {
	for _, name := range []string{"plain.mp4", "open.mov", "vp9.webm", "live.webm", "stream.ts", "fragments.mp4"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := ""
			for _, k := range kinds {
				if k.name == name {
					args = k.args
				}
			}
			disk, _ := NewDisk(generate(t, name, args))
			ctx := context.Background()
			f, err := Open(ctx, disk)
			if err != nil {
				t.Fatal(err)
			}
			video := f.First(Video)
			for at := 0.02; at < 5.9; at += 0.31 {
				samples, err := f.Span(ctx, video, at, at)
				if err != nil {
					t.Fatal(err)
				}
				if len(samples) == 0 || !samples[0].Key || samples[0].At > max(at, video.Start) {
					t.Fatalf("at %.2f: no keyframe before it", at)
				}
				if len(samples) > 60 {
					t.Errorf("at %.2f: %d samples", at, len(samples))
				}
				samples = slices.Clone(samples)
				sort.Slice(samples, func(i, j int) bool { return samples[i].At < samples[j].At })
				last := 0.0
				for _, s := range samples {
					if s.At <= at {
						last = s.At
					}
				}
				if at > video.Start && at-last > 0.0345 {
					t.Errorf("at %.3f: the frame shown is %.3f", at, last)
				}
			}
		})
	}
}

// A download that stopped still plays up to there, wherever in a packet it stopped.
func TestCutShort(t *testing.T) {
	for _, k := range kinds {
		if k.name != "sound.opus" && k.name != "sound.ogg" && k.name != "sound.flac" && k.name != "sound.mp3" {
			continue
		}
		data, err := os.ReadFile(generate(t, k.name, k.args))
		if err != nil {
			t.Fatal(err)
		}
		full, err := Open(context.Background(), Memory(data))
		if err != nil {
			t.Fatal(err)
		}
		whole := full.Tracks[0].End
		for cut := range 300 {
			file, err := Open(context.Background(), Memory(data[:len(data)*3/4+cut]))
			if err != nil {
				t.Errorf("%s cut at %d: %v", k.name, len(data)*3/4+cut, err)
				break
			}
			samples, err := file.Span(context.Background(), file.Tracks[0], 0, 100)
			if err != nil || len(samples) == 0 || samples[len(samples)-1].At < whole/2 {
				t.Errorf("%s cut at %d: %d packets, %v", k.name, len(data)*3/4+cut, len(samples), err)
				break
			}
		}
	}
}

func FuzzOpen(f *testing.F) {
	for _, name := range []string{"plain.mp4", "fragments.mp4", "vp8.webm", "live.webm", "stream.ts", "sound.flac", "sound.ogg", "sound.mp3", "sound.wav", "sound.aiff"} {
		for _, k := range kinds {
			if k.name == name {
				if data, err := os.ReadFile(generate(f, name, k.args)); err == nil {
					f.Add(data[:min(len(data), 60000)])
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx := context.Background()
		file, err := Open(ctx, Memory(data))
		if err != nil {
			return
		}
		for _, track := range file.Tracks {
			samples, err := file.Span(ctx, track, 1, 2)
			if err == nil && len(samples) < 2000 {
				_, _ = file.Load(ctx, track, samples)
			}
		}
	})
}
