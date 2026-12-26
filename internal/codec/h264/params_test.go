package h264

import (
	"bytes"
	"github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"
	"os/exec"
	"testing"
)

// units splits an Annex B stream.
func units(stream []byte) (nals [][]byte) {
	for _, part := range bytes.Split(stream, []byte{0, 0, 1}) {
		if part = bytes.TrimRight(part, "\x00"); len(part) > 0 {
			nals = append(nals, part)
		}
	}
	return nals
}

func TestParameters(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	stream, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1918x1078:r=30:d=0.2", "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-bf", "3", "-refs", "4", "-colorspace", "bt709", "-color_trc", "bt709", "-color_primaries", "bt709",
		"-x264-params", "cqm=jvt", "-f", "h264", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	var sequences [32]*sps
	found := 0
	for _, nal := range units(stream) {
		rbsp := bitstream.Unescape(nil, nal[1:])
		switch nal[0] & 31 {
		case 7:
			id, s, err := readSPS(rbsp)
			if err != nil {
				t.Fatal(err)
			}
			sequences[id] = s
			if w, h := s.mbWidth*16-s.left-s.right, s.mbHeight*16-s.top-s.bottom; w != 1918 || h != 1078 || s.matrix != 1 || s.reorder != 2 || s.refFrames != 4 {
				t.Errorf("%dx%d, matrix %d, reorder %d, refs %d", w, h, s.matrix, s.reorder, s.refFrames)
			}
			found++
		case 8:
			_, p, err := readPPS(rbsp, &sequences)
			if err != nil {
				t.Fatal(err)
			}
			if !p.cabac || !p.transform8x8 || p.scaling.four[0] != defaultFour[0] || p.scaling.eight[1] != defaultEight[1] {
				t.Errorf("%+v %v", p, *p.scaling)
			}
			found++
		}
	}
	if found != 2 {
		t.Errorf("found %d parameter sets", found)
	}
}
