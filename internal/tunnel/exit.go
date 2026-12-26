package tunnel

import (
	"context"
	"net"
	"sync"
	"time"
)

// openTimeout covers a WireGuard handshake: one round trip, repeated when a packet is lost.
const openTimeout = 4 * time.Second

// idle is how long a tunnel nothing uses stays open: long enough to serve an agent's next
// call, short enough to hand its device to another Rustle process and spare a laptop the keepalives.
const idle = 3 * time.Minute

// Exit opens a tunnel when a connection first needs one, and closes it when none has for a while.
type Exit struct {
	// profile gives the profile to open, and what to call once its tunnel has closed, with
	// whether it ever opened.
	profile func(ctx context.Context) (p *Profile, release func(opened bool), err error)

	mu    sync.Mutex
	open  *opened
	begun chan struct{} // closed when the opening in progress ends
	// failed is why the last opening failed, and when: a network that blocks WireGuard costs
	// one wait, not one for each request.
	failed   error
	failedAt time.Time
}

// failedRest is how long a failed opening isn't repeated.
const failedRest = time.Minute

type opened struct {
	tunnel  *Tunnel
	release func(bool)
	conns   map[net.Conn]bool
	idle    *time.Timer
}

// New is an exit through a profile, which only this process may be using.
func New(p *Profile) *Exit {
	return &Exit{profile: func(context.Context) (*Profile, func(bool), error) { return p, func(bool) {}, nil }}
}

func (e *Exit) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	o, err := e.get(ctx)
	if err != nil {
		// The Op net/http gives a proxy that can't be reached, so routes are skipped alike.
		return nil, &net.OpError{Op: "proxyconnect", Net: "wireguard", Err: err}
	}
	c, err := o.tunnel.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.open != o {
		c.Close()
		return nil, net.ErrClosed
	}
	t := &tracked{Conn: c, exit: e, in: o}
	o.conns[t] = true
	o.idle.Stop()
	return t, nil
}

// get is the open tunnel, opened by whichever caller comes first.
func (e *Exit) get(ctx context.Context) (*opened, error) {
	for {
		e.mu.Lock()
		if e.open != nil {
			o := e.open
			e.mu.Unlock()
			return o, nil
		}
		if e.begun == nil {
			if e.failed != nil && time.Since(e.failedAt) < failedRest {
				defer e.mu.Unlock()
				return nil, e.failed
			}
			break
		}
		begun := e.begun
		e.mu.Unlock()
		select {
		case <-begun:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	begun := make(chan struct{})
	e.begun = begun
	e.mu.Unlock()
	o, err := e.start(context.WithoutCancel(ctx))
	e.mu.Lock()
	e.begun = nil
	e.failed, e.failedAt = err, time.Now()
	if err == nil {
		e.open = o
		o.idle = time.AfterFunc(idle, func() { e.closeIdle(o) })
	}
	e.mu.Unlock()
	close(begun)
	return o, err
}

func (e *Exit) start(ctx context.Context) (*opened, error) {
	p, release, err := e.profile(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	t, err := Open(ctx, p)
	if err != nil {
		release(false)
		return nil, err
	}
	return &opened{tunnel: t, release: release, conns: map[net.Conn]bool{}}, nil
}

func (e *Exit) closeIdle(o *opened) {
	e.mu.Lock()
	unused := e.open == o && len(o.conns) == 0
	e.mu.Unlock()
	if unused {
		e.Close()
	}
}

// Close closes the tunnel and its connections; the next dial opens another, which often
// leaves from another address.
func (e *Exit) Close() {
	e.mu.Lock()
	o := e.open
	e.open = nil
	var conns []net.Conn
	if o != nil {
		o.idle.Stop()
		for c := range o.conns {
			conns = append(conns, c)
		}
	}
	e.mu.Unlock()
	if o == nil {
		return
	}
	for _, c := range conns {
		c.Close()
	}
	o.tunnel.Close()
	o.release(true)
}

type tracked struct {
	net.Conn
	exit *Exit
	in   *opened
}

func (t *tracked) Close() error {
	t.exit.mu.Lock()
	delete(t.in.conns, t)
	if len(t.in.conns) == 0 && t.exit.open == t.in {
		t.in.idle.Reset(idle)
	}
	t.exit.mu.Unlock()
	return t.Conn.Close()
}
