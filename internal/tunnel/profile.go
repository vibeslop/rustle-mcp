package tunnel

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Profile is the part of a WireGuard profile a client with one peer needs.
type Profile struct {
	private, public, shared string // keys, in hex as the device wants them
	addresses, dns          []netip.Addr
	mtu                     int
	// endpoint is the peer's host:port.
	endpoint string
}

// ParseProfile reads a WireGuard profile (wg-quick's format), keeping only its IPv4
// addresses. From Vercel, YouTube refused WARP's IPv6 exits five times in six; over IPv4
// alone, it refused none of about 90 calls.
func ParseProfile(text string) (*Profile, error) {
	p := &Profile{mtu: 1280}
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "#")
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		var err error
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "privatekey":
			p.private, err = hexKey(value)
		case "publickey":
			p.public, err = hexKey(value)
		case "presharedkey":
			p.shared, err = hexKey(value)
		case "address":
			p.addresses = append(p.addresses, ipv4s(value)...)
		case "dns":
			p.dns = append(p.dns, ipv4s(value)...)
		case "mtu":
			p.mtu, err = strconv.Atoi(value)
		case "endpoint":
			p.endpoint = value
		}
		if err != nil {
			// The value may be a key, so it stays out of the message.
			return nil, fmt.Errorf("the WireGuard profile's %s is malformed", strings.TrimSpace(name))
		}
	}
	if p.private == "" || p.public == "" || p.endpoint == "" || len(p.addresses) == 0 {
		return nil, fmt.Errorf("the WireGuard profile needs a PrivateKey, an IPv4 Address, a PublicKey and an Endpoint")
	}
	if len(p.dns) == 0 {
		p.dns = []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("1.0.0.1")}
	}
	return p, nil
}

func hexKey(value string) (string, error) {
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != 32 {
		return "", fmt.Errorf("not a key")
	}
	return hex.EncodeToString(key), nil
}

// ipv4s is the IPv4 addresses in a comma-separated list, prefix lengths dropped; host names
// (wg-quick allows search domains under DNS) are skipped.
func ipv4s(list string) []netip.Addr {
	var out []netip.Addr
	for _, item := range strings.Split(list, ",") {
		item, _, _ = strings.Cut(strings.TrimSpace(item), "/")
		if a, err := netip.ParseAddr(item); err == nil && a.Is4() {
			out = append(out, a)
		}
	}
	return out
}
