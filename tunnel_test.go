package main

import (
	"context"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// Local WARP needs an explicit opt-in. Hosted servers try the tunnel first.
// RUSTLE_PROXIES replaces either list.
func TestSetRoutes(t *testing.T) {
	t.Cleanup(func() { fetch.SetRoutes() })
	for _, c := range []struct {
		name, proxies, warp, proxy string
		hosted                     bool
		want                       []string
	}{
		{"local", "", "", "", false, []string{"usual"}},
		{"local with WARP", "", "1", "", false, []string{"usual", "tunnel"}},
		{"local unknown setting", "", "typo", "", false, []string{"usual"}},
		{"local without WARP", "", "0", "", false, []string{"usual"}},
		{"hosted", "", "", "", true, []string{"tunnel", "direct"}},
		{"hosted without WARP", "", "0", "", true, []string{"direct"}},
		{"hosted with a proxy", "", "", "http://127.0.0.1:9", true, []string{"tunnel", "usual", "direct"}},
		{"listed", "direct", "1", "", false, []string{"direct"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("RUSTLE_PROXIES", c.proxies)
			t.Setenv("RUSTLE_WARP", c.warp)
			// Windows treats both spellings as the same variable.
			t.Setenv("https_proxy", "")
			t.Setenv("HTTPS_PROXY", c.proxy)
			t.Setenv("WIREGUARD_CONFIG", "")
			closeTunnel, err := setRoutes(&rustle.Settings{CacheDir: t.TempDir()}, c.hosted)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeTunnel)
			var got []string
			for _, ctx := range fetch.Each(context.Background()) {
				got = append(got, fetch.Name(ctx))
			}
			if len(got) != len(c.want) {
				t.Fatalf("routes %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("routes %v, want %v", got, c.want)
				}
			}
		})
	}
	t.Setenv("RUSTLE_PROXIES", "ftp://example.com")
	if _, err := setRoutes(&rustle.Settings{CacheDir: t.TempDir()}, false); err == nil {
		t.Error("ftp:// accepted as a proxy")
	}
}
