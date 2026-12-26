package fetch

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func useRoutes(t *testing.T, list ...*Route) {
	t.Helper()
	SetRoutes(list...)
	t.Cleanup(func() { SetRoutes() })
}

func parse(t *testing.T, list string) []*Route {
	t.Helper()
	routes, err := ParseRoutes(list)
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

// now is where a request with no route of its own would go.
func now() Via { _, via := Pin(context.Background(), ""); return via }

func TestRoutesMoveDownWhileRefused(t *testing.T) {
	if _, err := ParseRoutes("ftp://example.com"); err == nil {
		t.Error("ftp:// accepted as a proxy")
	}
	useRoutes(t, parse(t, "http://127.0.0.1:1080, socks5://127.0.0.1:1081,direct")...)
	if now().index != 0 {
		t.Fatalf("route %d at first", now().index)
	}
	if !Refuse(now()) || now().index != 1 {
		t.Fatalf("route %d after refusing the first", now().index)
	}
	if !Refuse(now()) || now().index != 2 {
		t.Fatalf("route %d after refusing the second", now().index)
	}
	// Every route refused: back to the one refused longest ago, and nothing left to switch to.
	if Refuse(now()) || now().index != 0 {
		t.Fatalf("route %d with every route refused", now().index)
	}
	// After a rest, the preferred route gets another chance; the others still rest.
	routes.Lock()
	routes.list[0].refused = time.Now().Add(-routeRest)
	routes.Unlock()
	if now().index != 0 || Refuse(now()) {
		t.Fatalf("route %d after the first rested", now().index)
	}
}

// A refused tunnel is tried from other addresses before it counts as refused, and calls
// refused at the same address move it once between them.
func TestARefusedTunnelIsRenewed(t *testing.T) {
	renewed := 0
	useRoutes(t, Usual(), Tunnel(dialer.DialContext, func() { renewed++ }, true))
	if !Refuse(now()) || now().index != 1 {
		t.Fatalf("route %d after refusing the usual connection", now().index)
	}
	first := now()
	for range 2 {
		if !Refuse(first) || renewed != 1 {
			t.Fatalf("renewed %d times for the same address", renewed)
		}
	}
	Accept(now())
	for range maxRenewals {
		if !Refuse(now()) {
			t.Fatalf("gave up after %d renewals", renewed)
		}
	}
	if Refuse(now()) {
		t.Error("kept renewing past the limit")
	}
	// With both refused, the tunnel is ready again first.
	if now().index != 1 {
		t.Errorf("route %d with both refused", now().index)
	}
}

// With one route refused and the one behind it unreachable, requests go where they get an answer.
func TestAnUnreachableRouteIsTheLastChoice(t *testing.T) {
	useRoutes(t, Usual(), Tunnel(dialer.DialContext, func() {}, true))
	Refuse(now())
	lost(1)
	if now().index != 0 || Refuse(now()) {
		t.Errorf("route %d", now().index)
	}
}

func TestPinnedWorkKeepsItsRoute(t *testing.T) {
	useRoutes(t, parse(t, "http://127.0.0.1:1080,direct")...)
	ctx, via := Pin(context.Background(), "")
	Refuse(via)
	if Name(ctx) == "direct" || Name(context.Background()) != "direct" {
		t.Errorf("pinned to %s, others on %s", Name(ctx), Name(context.Background()))
	}
	// The route links were signed for is preferred while YouTube accepts it.
	routes.Lock()
	routes.list[0].refused = time.Time{}
	routes.Unlock()
	if ctx, _ := Pin(context.Background(), "direct"); Name(ctx) != "direct" {
		t.Errorf("preferred direct, got %s", Name(ctx))
	}
	Refuse(Via{index: 1})
	if ctx, _ := Pin(context.Background(), "direct"); Name(ctx) == "direct" {
		t.Error("pinned to a refused route")
	}
}

// The tunnel behind the usual connection carries YouTube's requests and nothing else.
func TestTheTunnelCarriesOnlyYouTube(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(r.Host)) }))
	defer site.Close()
	to := func(tag string, seen *[]string) *Route {
		r := newRoute(tag, nil, func(ctx context.Context, network, address string) (net.Conn, error) {
			*seen = append(*seen, address)
			u, _ := url.Parse(site.URL)
			return dialer.DialContext(ctx, network, u.Host)
		})
		return r
	}
	var usual, tunnel []string
	behind := to("tunnel", &tunnel)
	behind.renew, behind.youtubeOnly = func() {}, true
	useRoutes(t, to("usual", &usual), behind)
	Refuse(Via{})
	for _, u := range []string{"http://www.youtube.com/a", "http://rr1.googlevideo.com/b", "http://example.invalid/c", "http://notyoutube.com/d"} {
		if _, err := Get(context.Background(), u, Options{Timeout: 5 * time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	if len(tunnel) != 2 || len(usual) != 2 {
		t.Errorf("tunnel carried %v, the usual connection %v", tunnel, usual)
	}
}

// A tunnel that died is skipped: the retry goes out through the next proxy.
func TestRoutesSkipAProxyThatIsDown(t *testing.T) {
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()
	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A proxy is asked for the whole URL.
		if r.URL.Host != "example.invalid" {
			http.Error(w, "not proxied", http.StatusBadGateway)
			return
		}
		w.Write([]byte("via the second proxy"))
	}))
	defer alive.Close()
	useRoutes(t, parse(t, "http://"+deadAddr+","+alive.URL)...)
	ctx, _ := Pin(context.Background(), "")
	r, err := Get(ctx, "http://example.invalid/clip", Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != "via the second proxy" || now().index != 1 {
		t.Errorf("body %q, route %d", r.Body, now().index)
	}
}
