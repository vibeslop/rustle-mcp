package tools

import (
	"fmt"
	"math"
	"strings"

	"github.com/vibeslop/rustle-mcp/v2/internal/acoustics"
	"github.com/vibeslop/rustle-mcp/v2/internal/media"
)

// change is measured between decoded pictures, not planned sample times.
// Keep the quiet intervals too: they are the control for motion that would
// have occurred with or without the sound.
type change struct {
	from, to      int
	frame, region int
}

var regions = [9]string{"upper left", "top centre", "upper right", "left", "centre", "right", "lower left", "bottom centre", "lower right"}

func changes(frames []*media.Frame) []change {
	if len(frames) < 7 {
		return nil
	}
	var out []change
	for i := 1; i < len(frames); i++ {
		a, b := frames[i-1], frames[i]
		from, to := milliseconds(a.At), milliseconds(b.At)
		if to <= from || to-from > 1350 || a.Width != b.Width || a.Height != b.Height || b.Width < 12 || b.Height < 12 {
			continue
		}
		// A 36 x 36 thumbnail sampled directly from the pixels already
		// being shown. A cut, flash or camera pan is not a local action.
		var delta [9]int
		w, h := b.Width, b.Height
		for y := range 36 {
			row := (2*y + 1) * h / 72
			for x := range 36 {
				col := (2*x + 1) * w / 72
				j := 3 * (row*w + col)
				for k := range 3 {
					v := int(b.RGB[j+k]) - int(a.RGB[j+k])
					delta[y/12*3+x/12] += max(v, -v)
				}
			}
		}
		region, peak, sum := -1, 0, 0
		for j, d := range delta {
			sum += d
			if d > peak {
				peak, region = d, j
			}
		}
		if peak < 12*12*3*12 || peak*2 < sum {
			region = -1
		}
		out = append(out, change{from, to, i + 1, region})
	}
	return out
}

// A time selected because of a sound is not visual evidence. Require
// independent, local pixel changes at three separate occurrences and a
// much lower rate in the intervening frames. Never infer a cause.
func coincidence(groups []acoustics.Match, motion []change, step float64, cropped bool) []sound {
	if len(motion) < 6 {
		return nil
	}
	slack := min(220, max(55, int(math.Ceil(2000*step))))
	for _, g := range groups {
		if len(g.Hits) < 3 {
			continue
		}
		var at [9][]int
		var away [9]int
		var first [9]int
		local, controls := 0, 0
		k := 0
		for _, m := range motion {
			for k < len(g.Hits) && g.Hits[k].At < m.from {
				k++
			}
			// A sound near the start of a long interval cannot be
			// localised to the later frame. Don't count it as quiet.
			if k < len(g.Hits) && g.Hits[k].At <= m.to {
				for k+1 < len(g.Hits) && g.Hits[k+1].At <= m.to {
					k++
				}
				local++
				if m.region >= 0 && m.to-g.Hits[k].At <= slack {
					if len(at[m.region]) == 0 {
						first[m.region] = g.Hits[k].At
					}
					at[m.region] = append(at[m.region], m.frame)
				}
				k++
			} else {
				controls++
				if m.region >= 0 {
					away[m.region]++
				}
			}
		}
		for r, hits := range at {
			if len(hits) < 3 || 4*len(hits) < 3*local || controls < 3 || away[r]*4 > controls {
				continue
			}
			var frames []string
			for _, i := range hits[:min(4, len(hits))] {
				frames = append(frames, fmt.Sprintf("#%d", i))
			}
			where := regions[r]
			if cropped {
				where += " of crop"
			}
			return []sound{{At: float64(first[r]) / 1000, Line: fmt.Sprintf("[similar sounds as %s changed near %s]", where, strings.Join(frames, ", ")), Relation: true}}
		}
	}
	return nil
}
