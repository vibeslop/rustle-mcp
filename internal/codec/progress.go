package codec

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// Progress is how much of a picture is done, for the decoding of later pictures that begins
// before its end: each waits only for the rows it takes something from.
type Progress struct {
	rows atomic.Int32
	mu   sync.Mutex
	more sync.Cond
}

// Whole is more rows than any picture has.
const Whole = 1 << 30

// Reset is for a picture that is used again.
func (p *Progress) Reset() { p.rows.Store(0) }

// Reach says that the first rows are as they will stay.
func (p *Progress) Reach(rows int) {
	p.mu.Lock()
	p.rows.Store(int32(rows))
	if p.more.L != nil {
		p.more.Broadcast()
	}
	p.mu.Unlock()
}

// Has is whether the first rows are done.
func (p *Progress) Has(rows int) bool { return int(p.rows.Load()) >= rows }

// Await returns once the first rows are done.
func (p *Progress) Await(rows int) {
	if p.Has(rows) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.more.L == nil {
		p.more.L = &p.mu
	}
	for !p.Has(rows) {
		p.more.Wait()
	}
}

// Threaded is a decoder that can work on several pictures at once. It then returns pictures
// some samples later than it could, and errors with a later sample than the one they are of.
type Threaded interface {
	Threads(n int)
}

// Loud makes Rescue pass panics on. Tests set it, so that none goes unseen.
var Loud bool

// Rescue makes an error of a panic, from damage in a stream that a decoder doesn't expect:
// a strange file must not end the program. It is deferred.
func Rescue(err *error) {
	if Loud {
		return
	}
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: %v", ErrDamaged, r)
	}
}
