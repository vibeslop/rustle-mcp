package media

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
)

// host serves files as a web server does, and counts what it sent.
type host struct {
	dir string
	// whole is a server that knows no ranges.
	whole bool
	sent  atomic.Int64
}

func (h *host) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	if h.whole {
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	}
	http.FileServer(http.Dir(h.dir)).ServeHTTP(w, r)
	h.sent.Add(int64(w.Body.Len()))
	resp := w.Result()
	resp.Request, resp.ContentLength = r, int64(w.Body.Len())
	return resp, nil
}

// TestMediaOnTheWeb compares what a video gives through each way of serving it with what the
// file itself gives.
func TestMediaOnTheWeb(t *testing.T) {
	ctx, s := context.Background(), settings(t)
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	ff(t, "-f", "lavfi", "-i", "testsrc2=s=320x180:r=30:d=14", "-f", "lavfi", "-i", "aevalsrc='0.4*sin(2*PI*440*t)*(1+sin(2*PI*3*t))/2+0.1*sin(2*PI*(200+100*t)*t)':s=48000:d=14",
		"-c:v", "libx264", "-g", "60", "-c:a", "aac", "-b:a", "160k", in("all.mp4"))
	copied := func(name string, args ...string) {
		if err := os.MkdirAll(in(name), 0o755); err != nil {
			t.Fatal(err)
		}
		// With backslashes, ffmpeg writes init.mp4 in the working directory.
		playlist := filepath.ToSlash(in(name + "/list.m3u8"))
		ff(t, append(append([]string{"-i", in("all.mp4"), "-c", "copy"}, args...), "-hls_time", "4", "-hls_playlist_type", "vod", playlist)...)
	}
	copied("ts")
	copied("pieces", "-hls_segment_type", "fmp4")
	copied("one", "-hls_segment_type", "fmp4", "-hls_flags", "single_file")
	copied("bytes", "-hls_flags", "single_file")
	key := []byte("0123456789abcdef")
	if err := os.WriteFile(in("secret"), key, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in("info"), []byte("../secret\n"+in("secret")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	copied("locked", "-hls_key_info_file", in("info"))
	copied("sound", "-vn", "-hls_segment_type", "fmp4")
	copied("silent", "-an", "-hls_segment_type", "fmp4")
	master := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"x\",DEFAULT=YES,URI=\"sound/list.m3u8\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=640x360,CODECS=\"av01.0.05M.08\",AUDIO=\"a\"\nnone/list.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=100000,RESOLUTION=160x90,CODECS=\"avc1.64000d,mp4a.40.2\",AUDIO=\"a\"\nnone/list.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=320x180,CODECS=\"avc1.64000d,mp4a.40.2\",AUDIO=\"a\"\nsilent/list.m3u8\n"
	if err := os.WriteFile(in("master.m3u8"), []byte(master), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in("live.m3u8"), []byte("#EXTM3U\n#EXTINF:4,\nts/list0.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	look := func(input string, at float64) []byte {
		t.Helper()
		f, err := FrameAt(ctx, &Input{Input: input, Native: [2]int{320, 180}, FPS: 30}, at, [2]int{320, 180}, nil, s)
		if err != nil {
			t.Fatalf("%s at %v: %v", input, at, err)
		}
		return f.RGB
	}
	listen := func(input string, from, to float64) []float32 {
		t.Helper()
		pcm, err := DecodePCM(ctx, input, from, to, s, PCMOptions{Rate: 16000, Mono: true})
		if err != nil {
			t.Fatalf("%s %v to %v: %v", input, from, to, err)
		}
		return pcm.Channels[0]
	}
	h := &host{dir: dir}
	fetch.SetTransport(h)
	defer fetch.SetTransport(nil)
	for _, name := range []string{"all.mp4", "whole.mp4", "ts/list.m3u8", "pieces/list.m3u8", "one/list.m3u8", "bytes/list.m3u8", "locked/list.m3u8", "master.m3u8"} {
		h.whole = name == "whole.mp4"
		url := "https://media.example/" + strings.Replace(name, "whole", "all", 1)
		Forget()
		info, err := Describe(ctx, url)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if math.Abs(info.Duration-14) > 0.1 || info.Width != 320 || !info.HasAudio {
			t.Errorf("%s: %+v", name, info)
		}
		// HLS keeps the 21 ms an AAC encoder puts before the sound, which MP4 cuts. These are
		// times late enough in a frame to show the same one 21 ms on.
		lead := 0
		if strings.HasSuffix(name, ".m3u8") {
			lead = 1024 / 3
		}
		for _, at := range []float64{0.024, 3.924, 4.124, 9.524, 13.924} {
			if !bytes.Equal(look(url, at), look(in("all.mp4"), at)) {
				t.Errorf("%s: another frame at %v", name, at)
			}
		}
		for _, span := range [][2]float64{{0, 14}, {3.5, 4.5}, {9.1, 9.6}} {
			a, b := listen(url, span[0], span[1]), listen(in("all.mp4"), span[0], span[1])
			noise, signal := 0.0, 0.0
			for i := 800; i < min(len(a), len(b))-800; i++ {
				d := float64(a[i+lead] - b[i])
				noise, signal = noise+d*d, signal+float64(b[i])*float64(b[i])
			}
			if db := 10 * math.Log10(signal/(noise+1e-12)); db < 15 || len(a) < len(b)-800 {
				t.Errorf("%s: sound from %v is %.1f dB from the file's, %d samples for %d", name, span[0], db, len(a), len(b))
			}
		}
	}
	h.whole = false
	Forget()
	if _, err := Describe(ctx, "https://media.example/live.m3u8"); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Errorf("a live stream: %v", err)
	}
	if _, err := Describe(ctx, "https://media.example/missing.mp4"); err == nil {
		t.Error("a missing file opened")
	}
}

// One frame of a long file costs its index and the bytes of that moment.
func TestOneFrameOfALongFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "long.mp4")
	ff(t, "-f", "lavfi", "-i", "testsrc2=s=1280x720:r=30:d=30,noise=alls=20:allf=t", "-c:v", "libx264", "-preset", "ultrafast", "-g", "60", "-b:v", "8M", path)
	h := &host{dir: dir}
	fetch.SetTransport(h)
	defer fetch.SetTransport(nil)
	Forget()
	input := &Input{Input: "https://media.example/long.mp4", Native: [2]int{1280, 720}, FPS: 30}
	if _, err := FrameAt(context.Background(), input, 20.5, [2]int{640, 360}, nil, settings(t)); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if sent := h.sent.Load(); sent > info.Size()/4 {
		t.Errorf("read %d of %d bytes for one frame", sent, info.Size())
	}
}
