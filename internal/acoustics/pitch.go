package acoustics

import (
	"math"
	"slices"
	"strconv"
)

// Pitch is the frequency of a steady tone in [start, end): a beep, a hum, a bell, a held
// note. It is false when the pitch wanders (speech, a melody), when there is none, or when
// other sounds cover it. Tones from 55 to 4000 Hz are found, within 5 cents.
func (a *Audio) Pitch(start, end float64) (float64, bool) {
	part := a.cut(start, end)
	x := part.mono()
	// Below 25 ms there aren't two periods of a low tone to compare.
	size := a.Rate / 20
	if len(x) < size+size/2 {
		return 0, false
	}
	loudest := 0.0
	var tones []float64
	// At most 60 readings, spread over the sound.
	hop := max(a.Rate/100, (len(x)-size)/60)
	var power []float64
	for at := 0; at+size <= len(x); at += hop {
		p := 0.0
		for _, v := range x[at : at+size] {
			p += float64(v) * float64(v)
		}
		power = append(power, p/float64(size))
		loudest = max(loudest, p/float64(size))
	}
	if loudest < 1e-6 {
		return 0, false
	}
	audible := 0
	for _, p := range power {
		if p >= loudest/100 {
			audible++
		}
	}
	if audible < 5 {
		return 0, false
	}
	// Stop as soon as the remaining readings cannot make a steady tone.
	// Speech and noise often rule it out in the first few windows.
	missed := 0
	for i, p := range power {
		if p < loudest/100 { // a pause between beeps
			continue
		}
		hz, clear := period(x[i*hop:i*hop+size], a.Rate)

		if clear {
			tones = append(tones, hz)
		} else {
			missed++
			if 5*missed > audible {
				return 0, false
			}
		}
	}
	if len(tones) < 5 {
		return 0, false
	}
	slices.Sort(tones)
	middle := tones[len(tones)/2]
	// Steady: the middle 80% stay within half a semitone.
	low, high := tones[len(tones)/10], tones[len(tones)-1-len(tones)/10]
	if 12*math.Log2(high/low) > 0.5 {
		return 0, false
	}
	return middle, true
}

// period is the pitch of one window by YIN (de Cheveigné and Kawahara, 2002): the shortest
// lag at which the signal nearly repeats itself. clear is false when nothing repeats.
func period(x []float32, rate int) (hz float64, clear bool) {
	half := len(x) / 2
	longest := min(half, rate/55)
	shortest := max(2, rate/4000)
	diff := make([]float64, longest+1)
	sum := 0.0
	best := 0
	lowest := math.Inf(1)
	for lag := 1; lag <= longest; lag++ {
		d := 0.0
		for i := range half {
			e := float64(x[i]) - float64(x[i+lag])
			d += e * e
		}
		sum += d
		diff[lag] = 1
		if sum > 0 {
			diff[lag] = d * float64(lag) / sum
		}
	}
	for lag := shortest; lag < longest; lag++ {
		if diff[lag] < 0.12 {
			for lag+1 < longest && diff[lag+1] < diff[lag] {
				lag++
			}
			best, lowest = lag, diff[lag]
			break
		}
	}
	if best == 0 || lowest >= 0.12 {
		return 0, false
	}
	hz = float64(rate) / finer(diff, best)
	return hz, hz <= 4000
}

// finer places the dip at best between the samples of diff: a high tone's period is a few
// samples, so that matters. Later repetitions of the same period pin it down further.
func finer(diff []float64, best int) float64 {
	at := func(lag int) float64 {
		l, m, r := diff[lag-1], diff[lag], diff[lag+1]
		if bend := l - 2*m + r; bend > 0 {
			return float64(lag) + max(-1, min(1, (l-r)/(2*bend)))
		}
		return float64(lag)
	}
	lag := at(best)
	for times := 2; ; times++ {
		near := int(math.Round(lag * float64(times)))
		if near+2 >= len(diff)-1 {
			break
		}
		low := near
		for _, c := range []int{near - 1, near + 1} {
			if diff[c] < diff[low] {
				low = c
			}
		}
		if diff[low] > 0.12 { // the repetition falls between two samples
			continue
		}
		// On a slope rather than in a dip there is no repetition to read. Followed all the same,
		// it would drag the lag to nothing, and this loop would never end.
		if closer := at(low) / float64(times); math.Abs(closer-float64(best)) <= 1 {
			lag = closer
		}
	}
	return lag
}

// Note names a frequency on the piano, A4 being 440 Hz.
func Note(hz float64) string {
	n := int(math.Round(12*math.Log2(hz/440))) + 69
	return [...]string{"C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"}[((n%12)+12)%12] + strconv.Itoa(int(math.Floor(float64(n)/12))-1)
}
