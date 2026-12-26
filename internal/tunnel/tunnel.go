// Package tunnel is a WireGuard client inside the process: its connections leave through
// the tunnel, and nothing else on the machine does. It needs no privileges and runs over
// whatever route the machine already uses, a VPN included.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// Tunnel is an open tunnel.
type Tunnel struct {
	device *device.Device
	net    *netstack.Net
}

// warpHost and warpPorts are where Cloudflare's WARP answers, whatever port its registration
// names; the app tries these too.
var (
	warpHost  = netip.MustParsePrefix("162.159.192.0/24")
	warpPorts = []int{2408, 500, 1701, 4500}
)

// Open starts a tunnel and waits until traffic comes back through it. A handshake alone
// doesn't show that: the peer can finish one and still send its replies elsewhere, so a
// tunnel that stays silent is opened again.
func Open(ctx context.Context, p *Profile) (*Tunnel, error) {
	peers, err := peersOf(ctx, p.endpoint)
	if err != nil {
		return nil, err
	}
	return openPeers(ctx, p, peers)
}

func openPeers(ctx context.Context, p *Profile, peers []string) (*Tunnel, error) {
	for {
		// Time for every address in turn, then a fresh start: a peer ignores a handshake that
		// follows another within 20 ms, and WireGuard would repeat it only after 5 seconds.
		try, cancel := context.WithTimeout(ctx, time.Duration(len(peers)+2)*step)
		t, err := open(try, p, peers)
		if err != nil && try.Err() == nil {
			cancel()
			return nil, err // not a matter of time
		}
		cancel()
		if err == nil {
			check, cancel := context.WithTimeout(ctx, replyTimeout)
			_, err = t.net.LookupContextHost(check, "www.youtube.com")
			cancel()
			if err == nil {
				return t, nil
			}
			t.Close()
			err = errors.New("nothing comes back through the WireGuard tunnel")
		}
		if ctx.Err() != nil {
			return nil, err
		}
	}
}

// replyTimeout is for one DNS lookup, normally under 50 ms.
const replyTimeout = 800 * time.Millisecond

func open(ctx context.Context, p *Profile, peers []string) (*Tunnel, error) {
	stack, network, err := netstack.CreateNetTUN(p.addresses, p.dns, p.mtu)
	if err != nil {
		return nil, err
	}
	dev := device.NewDevice(stack, &bind{Bind: conn.NewStdNetBind(), peers: peers}, device.NewLogger(device.LogLevelSilent, ""))
	config := fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=0.0.0.0/0\npersistent_keepalive_interval=25\n", p.private, p.public, peers[0])
	if p.shared != "" {
		config += "preshared_key=" + p.shared + "\n"
	}
	t := &Tunnel{device: dev, net: network}
	if err = dev.IpcSet(config); err == nil {
		err = dev.Up()
	}
	// The keepalive starts the handshake; requests wait for it either way, and here a peer
	// that never answers fails in seconds rather than at a request's own deadline.
	for err == nil && !t.up() {
		select {
		case <-ctx.Done():
			err = errors.New("the WireGuard peer doesn't answer")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// up is true once a handshake has finished.
func (t *Tunnel) up() bool {
	state, err := t.device.IpcGet()
	if err != nil {
		return false
	}
	_, after, found := strings.Cut(state, "last_handshake_time_sec=")
	seconds, _, _ := strings.Cut(after, "\n")
	return found && seconds != "0"
}

// DialContext connects through the tunnel, names looked up by the profile's DNS servers
// through it too.
func (t *Tunnel) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return t.net.DialContext(ctx, network, address)
}

func (t *Tunnel) Close() { t.device.Close() }

// peersOf is every address:port the endpoint may answer on.
func peersOf(ctx context.Context, endpoint string) ([]string, error) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, errors.New("the WireGuard profile's Endpoint is not host:port")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil || len(addresses) == 0 {
		return nil, fmt.Errorf("the WireGuard endpoint %s has no IPv4 address", host)
	}
	var peers []string
	for _, a := range addresses {
		a = a.Unmap()
		peers = append(peers, net.JoinHostPort(a.String(), port))
		if !warpHost.Contains(a) {
			continue
		}
		for _, p := range warpPorts {
			if s := strconv.Itoa(p); s != port {
				peers = append(peers, net.JoinHostPort(a.String(), s))
			}
		}
	}
	return peers, nil
}
