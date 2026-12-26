package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// Route is one way out to the network: the machine's own connection, a proxy, or a tunnel.
// YouTube trusts some addresses more than others, and its trust in one can drop at any
// time, so Rustle keeps several and moves down the list while YouTube refuses the one in use.
type Route struct {
	// name goes into cached records, so a proxy's holds no credentials.
	name string
	// Two pools of connections: a hedged copy goes out on a connection of its own, since
	// HTTP/2 would otherwise put it on the stalled one.
	pools [2]*http.Transport
	// renew leaves from another address from the next connection on; nil when there is one.
	renew func()
	// youtubeOnly routes carry nothing else.
	youtubeOnly bool

	refused  time.Time
	down     time.Time
	exit     int // how many times it was renewed
	renewals int // since YouTube last accepted it
}

// A refused address is skipped for routeRest, then gets another chance, since the first
// route is the preferred one. A tunnel is refused by the connection, not for long: of 17
// opened within minutes YouTube accepted 8, and one exit address went from refused to
// accepted in seconds. So a refused tunnel is reopened up to maxRenewals times first
// (about 250 ms a try, half of which succeed), and rests only briefly.
const (
	routeRest   = 10 * time.Minute
	renewedRest = 15 * time.Second
	maxRenewals = 6
	// downRest is for a proxy or tunnel that can't be reached at all.
	downRest = 2 * time.Minute
)

// ready is when the route's rest ends, a past time when it isn't resting.
func (r *Route) ready() time.Time {
	rest := routeRest
	if r.renew != nil {
		rest = renewedRest
	}
	refused, down := r.refused.Add(rest), r.down.Add(downRest)
	if down.After(refused) {
		return down
	}
	return refused
}

func (r *Route) resting() bool { return r.ready().After(time.Now()) }

func newRoute(name string, proxy func(*http.Request) (*url.URL, error), dial func(ctx context.Context, network, address string) (net.Conn, error)) *Route {
	r := &Route{name: name}
	for i := range r.pools {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = 16
		t.Proxy = proxy
		t.DialContext = dial
		r.pools[i] = t
	}
	return r
}

var dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}

// Usual is the machine's own connection, through HTTPS_PROXY when that is set.
func Usual() *Route { return newRoute("usual", http.ProxyFromEnvironment, dialer.DialContext) }

// Direct is the machine's own connection, whatever HTTPS_PROXY says.
func Direct() *Route { return newRoute("direct", nil, dialer.DialContext) }

// Tunnel is a route whose connections dial opens. An error opening the tunnel itself, not a
// connection through it, is a net.OpError with the Op "proxyconnect", as a proxy's is.
func Tunnel(dial func(ctx context.Context, network, address string) (net.Conn, error), renew func(), youtubeOnly bool) *Route {
	r := newRoute("tunnel", nil, dial)
	r.renew, r.youtubeOnly = renew, youtubeOnly
	for _, t := range r.pools {
		// A tunnel can go quiet without closing its connections, after a laptop slept, say.
		t.TLSHandshakeTimeout = 2500 * time.Millisecond
		t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 3 * time.Second}
	}
	return r
}

// ParseRoutes reads RUSTLE_PROXIES: proxies separated by commas, "direct" for none.
func ParseRoutes(list string) ([]*Route, error) {
	var out []*Route
	for _, p := range strings.Split(list, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == "direct" {
			out = append(out, Direct())
			continue
		}
		u, err := url.Parse(p)
		if err != nil || u.Host == "" || !(u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "socks5" || u.Scheme == "socks5h") {
			return nil, fmt.Errorf("RUSTLE_PROXIES: %q is not a proxy URL (http://host:port, socks5://host:port) or direct", p)
		}
		out = append(out, newRoute("proxy-"+rustle.HashKey(p)[:12], http.ProxyURL(u), dialer.DialContext))
	}
	return out, nil
}

var routes = struct {
	sync.Mutex
	list []*Route
}{list: []*Route{Usual()}}

// usual carries what must not wait for a tunnel: this machine's own addresses, and the
// request that registers one.
var usual = Usual()

// SetRoutes makes requests leave through the first of these routes YouTube hasn't refused
// lately; with none, through the machine's own connection.
func SetRoutes(list ...*Route) {
	if len(list) == 0 {
		list = []*Route{Usual()}
	}
	routes.Lock()
	routes.list = list
	routes.Unlock()
}

// current is the index of the route YouTube requests take now: the first that isn't
// resting. When all are, it is the one rested soonest of those that can be reached: a refusal
// says more than no answer.
func current() int {
	best := 0
	var soonest time.Time
	for i, r := range routes.list {
		if !r.resting() {
			return i
		}
		ready := r.ready()
		if time.Since(r.down) < downRest {
			ready = ready.Add(routeRest)
		}
		if soonest.IsZero() || ready.Before(soonest) {
			best, soonest = i, ready
		}
	}
	return best
}

// Via is a route as one piece of work uses it.
type Via struct{ index, exit int }

type (
	viaKey   struct{}
	usualKey struct{}
)

// Outside is ctx for requests that take the usual connection, whatever the routes.
func Outside(ctx context.Context) context.Context { return context.WithValue(ctx, usualKey{}, true) }

// Pin keeps ctx's requests on one route: media links are signed for the address that asked
// for them, so what is resolved together is fetched together. The route is the one named, unless it
// is resting or gone, or else the one YouTube requests take now.
func Pin(ctx context.Context, name string) (context.Context, Via) {
	routes.Lock()
	defer routes.Unlock()
	i := current()
	for j, r := range routes.list {
		if r.name == name && !r.resting() {
			i = j
		}
	}
	via := Via{i, routes.list[i].exit}
	return context.WithValue(ctx, viaKey{}, via), via
}

// Pinned is true for a ctx from Pin or Each.
func Pinned(ctx context.Context) bool { _, ok := ctx.Value(viaKey{}).(Via); return ok }

// Each is ctx pinned to every route in turn, the preferred first, for requests one route may
// be refused and another not.
func Each(ctx context.Context) []context.Context {
	routes.Lock()
	defer routes.Unlock()
	var out []context.Context
	for i, r := range routes.list {
		out = append(out, context.WithValue(ctx, viaKey{}, Via{i, r.exit}))
	}
	return out
}

// Name names the route ctx's YouTube requests take, to keep with what it was given.
func Name(ctx context.Context) string {
	routes.Lock()
	defer routes.Unlock()
	return routes.list[indexFor(ctx)].name
}

// Doubted is true when a refusal on ctx's route is about its address: it is a tunnel, or
// was refused before. Asking again from there under another identity is then a waste.
func Doubted(ctx context.Context) bool {
	routes.Lock()
	defer routes.Unlock()
	r := routes.list[indexFor(ctx)]
	return r.renew != nil || !r.refused.IsZero()
}

// indexFor is the route ctx was pinned to, unless that one went down, or the current one.
func indexFor(ctx context.Context) int {
	if via, ok := ctx.Value(viaKey{}).(Via); ok && via.index < len(routes.list) && time.Since(routes.list[via.index].down) >= downRest {
		return via.index
	}
	return current()
}

// Accept records that YouTube answered on a route.
func Accept(via Via) {
	routes.Lock()
	defer routes.Unlock()
	if via.index < len(routes.list) && routes.list[via.index].exit == via.exit {
		routes.list[via.index].renewals = 0
		routes.list[via.index].refused = time.Time{}
	}
}

// Refuse marks a route as refused, and is whether trying again now takes another route, or
// leaves this one from another address.
func Refuse(via Via) bool {
	routes.Lock()
	defer routes.Unlock()
	if via.index >= len(routes.list) {
		return false
	}
	r := routes.list[via.index]
	if r.exit != via.exit {
		// Another call was refused here too, and renewed it already.
		return true
	}
	if r.renew != nil && time.Since(r.down) >= downRest {
		r.renew()
		for _, t := range r.pools {
			t.CloseIdleConnections()
		}
		r.exit++
		if r.renewals < maxRenewals {
			r.renewals++
			return true
		}
		r.renewals = 0
	}
	r.refused = time.Now()
	next := current()
	if next == via.index || routes.list[next].resting() {
		return false
	}
	fmt.Fprintf(os.Stderr, "rustle: YouTube refused route %d of %d (%s); using route %d (%s)\n", via.index+1, len(routes.list), r.name, next+1, routes.list[next].name)
	return true
}

// lost marks a route that couldn't be reached at all, and is skipped for a while.
func lost(index int) {
	routes.Lock()
	defer routes.Unlock()
	if index >= 0 && index < len(routes.list) && len(routes.list) > 1 {
		routes.list[index].down = time.Now()
	}
}

// routed sends each request down its route, on one of the route's two pools.
type routed struct{ pool int }

func (t routed) RoundTrip(req *http.Request) (*http.Response, error) {
	r, i := usual, -1
	if host := req.URL.Hostname(); req.Context().Value(usualKey{}) == nil && !loopback(host) {
		routes.Lock()
		if i = indexFor(req.Context()); routes.list[i].youtubeOnly && !youtube(host) {
			i = 0
		}
		r = routes.list[i]
		routes.Unlock()
	}
	resp, err := r.pools[t.pool].RoundTrip(req)
	if err != nil && req.Context().Err() == nil && unreachable(err) {
		// The retry takes the next route.
		lost(i)
	}
	return resp, err
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

var youtubeHosts = []string{"youtube.com", "googlevideo.com", "ytimg.com", "youtube-nocookie.com", "youtu.be"}

func youtube(host string) bool {
	host = strings.ToLower(host)
	for _, h := range youtubeHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// unreachable is true when the proxy or tunnel itself couldn't be reached.
func unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "proxyconnect"
}
