package hearing

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"sync"
)

// PassCache retains a little over two minutes of both detectors' output
// after the much larger decoded samples and spectra have gone away. The zero
// value is ready to use. It never contains audio, labels or recording IDs.
type PassCache struct {
	sync.Mutex
	recent []scored
	size   int
}

type passKey struct {
	detector *detector
	at       int64
	input    [sha256.Size]byte
}

type scored struct {
	key  passKey
	rows [][]float32
}

func (s scored) bytes() int { return len(s.rows) * (24 + 4*s.key.detector.answers) }

// Even two seeks to the same point in the same file can decode differently
// at the edges. Reuse a pass only when its entire model input agrees, down
// to the bits of the last band. No approximate match or joined score qualifies.
func (a *Analysis) key(p pass) passKey {
	h := sha256.New()
	var buf [4096]byte
	x := a.input(p)
	for len(x) > 0 {
		n := min(len(x), len(buf)/4)
		for i, v := range x[:n] {
			binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
		}
		h.Write(buf[:4*n])
		x = x[n:]
	}
	at := a.start + int64(p.first*a.model.frames*hop)
	key := passKey{detector: a.model, at: at}
	h.Sum(key.input[:0])
	return key
}

func (c *PassCache) get(key passKey) [][]float32 {
	c.Lock()
	defer c.Unlock()
	for i, v := range c.recent {
		if v.key == key {
			copy(c.recent[i:], c.recent[i+1:])
			c.recent[len(c.recent)-1] = v
			return v.rows
		}
	}
	return nil
}

const cachedBytes = 14 << 20

func (c *PassCache) put(key passKey, rows [][]float32) {
	c.Lock()
	defer c.Unlock()
	// Concurrent calls may have completed the same pass.
	for _, v := range c.recent {
		if v.key == key {
			return
		}
	}
	s := scored{key, rows}
	c.size += s.bytes()
	c.recent = append(c.recent, s)
	for c.size > cachedBytes {
		c.size -= c.recent[0].bytes()
		copy(c.recent, c.recent[1:])
		c.recent[len(c.recent)-1] = scored{}
		c.recent = c.recent[:len(c.recent)-1]
	}
}
