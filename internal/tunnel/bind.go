package tunnel

import (
	"slices"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
)

// bind sends a handshake to each address the peer may answer on, one after another until one
// does, and WireGuard then keeps to that one. Networks drop WARP's ports unevenly: on one,
// within minutes, 2408 went from answering to silent while 500 and 4500 answered. Sending to
// all at once stalled two openings in eight for ten seconds: each port may reach another of the
// peer's machines, and replies can go to one whose session isn't in use.
type bind struct {
	conn.Bind
	peers []string

	mu    sync.Mutex
	last  time.Time // when a packet last arrived
	begun time.Time // when the newest handshake was sent
}

// step is how long an address gets to answer; peers are tens of milliseconds away. WireGuard
// itself repeats a handshake after 5 seconds, too long for a caller when one packet is lost.
const step = 250 * time.Millisecond

// answered is the address that last answered, tried first from then on.
var answered struct {
	sync.Mutex
	peer string
}

func (b *bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	receive, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	for i, fn := range receive {
		receive[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := fn(packets, sizes, eps)
			if err == nil && n > 0 {
				b.mu.Lock()
				b.last = time.Now()
				b.mu.Unlock()
				if response(packets[0][:sizes[0]]) {
					answered.Lock()
					answered.peer = eps[0].DstToString()
					answered.Unlock()
				}
			}
			return n, err
		}
	}
	return receive, actual, nil
}

func (b *bind) Send(bufs [][]byte, ep conn.Endpoint) error {
	if len(bufs) != 1 || !initiation(bufs[0]) {
		return b.Bind.Send(bufs, ep)
	}
	packet := append([]byte(nil), bufs[0]...)
	peers := slices.Clone(b.peers)
	answered.Lock()
	if i := slices.Index(peers, answered.peer); i > 0 {
		peers[0], peers[i] = peers[i], peers[0]
	}
	answered.Unlock()
	b.mu.Lock()
	begun := time.Now()
	b.begun = begun
	b.mu.Unlock()
	for i, peer := range peers[1:] {
		time.AfterFunc(time.Duration(i+1)*step, func() {
			b.mu.Lock()
			waiting := b.begun == begun && !b.last.After(begun)
			b.mu.Unlock()
			if waiting {
				_ = b.to(peer, packet)
			}
		})
	}
	return b.to(peers[0], packet)
}

func (b *bind) to(peer string, packet []byte) error {
	e, err := b.Bind.ParseEndpoint(peer)
	if err != nil {
		return err
	}
	// A copy: the socket may still hold the last one.
	return b.Bind.Send([][]byte{append([]byte(nil), packet...)}, e)
}

// WireGuard's two handshake messages, by type and length.
func initiation(packet []byte) bool { return len(packet) == 148 && packet[0] == 1 }
func response(packet []byte) bool   { return len(packet) == 92 && packet[0] == 2 }
