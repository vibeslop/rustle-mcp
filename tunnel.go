package main

import (
	"net/url"
	"os"
	"path/filepath"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
	"github.com/vibeslop/rustle-mcp/v2/internal/tunnel"
)

// setRoutes gives Rustle its ways out to the network: RUSTLE_PROXIES as listed, or its own.
//
// A local server uses a tunnel only when configured and only after YouTube refuses the
// usual connection. Hosted, the tunnel comes first and carries everything: YouTube refuses most
// hosting providers' addresses, but a VPN's can pass. A proxy set on the host (a paid one,
// say) is used only while YouTube refuses the tunnel, and then none.
//
// The tunnel's profile is WIREGUARD_CONFIG when set, any VPN's or a saved WARP one, else a
// free Cloudflare WARP device, registered when first needed.
func setRoutes(settings *rustle.Settings, hosted bool) (closeTunnel func(), err error) {
	closeTunnel = func() {}
	list, err := fetch.ParseRoutes(os.Getenv("RUSTLE_PROXIES"))
	if err != nil {
		return closeTunnel, err
	}
	if len(list) == 0 {
		exit, err := exitFor(settings, hosted)
		if err != nil {
			return closeTunnel, err
		}
		if exit != nil {
			closeTunnel = exit.Close
			list = append(list, fetch.Tunnel(exit.DialContext, exit.Close, !hosted))
		}
		switch {
		case !hosted:
			list = append([]*fetch.Route{fetch.Usual()}, list...)
		case viaProxy():
			list = append(list, fetch.Usual(), fetch.Direct())
		default:
			list = append(list, fetch.Direct())
		}
	}
	fetch.SetRoutes(list...)
	return closeTunnel, nil
}

func exitFor(settings *rustle.Settings, hosted bool) (*tunnel.Exit, error) {
	if text := os.Getenv("WIREGUARD_CONFIG"); text != "" {
		profile, err := tunnel.ParseProfile(text)
		if err != nil {
			return nil, err
		}
		return tunnel.New(profile), nil
	}
	// A refused request alone must never register a local device.
	if warp := os.Getenv("RUSTLE_WARP"); warp == "0" || !hosted && warp != "1" {
		return nil, nil
	}
	return tunnel.WARP(filepath.Join(settings.CacheDir, "warp")), nil
}

// viaProxy is true when the environment names a proxy for YouTube.
func viaProxy() bool {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if u, err := url.Parse(os.Getenv(name)); err == nil && u.String() != "" {
			return true
		}
	}
	return false
}
