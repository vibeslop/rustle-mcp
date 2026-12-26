package tunnel

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func keys(t *testing.T) (private, public []byte) {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k.Bytes(), k.PublicKey().Bytes()
}

func profileText(private, public []byte, endpoint string) string {
	b := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.9.0.2/32, 2606:4700:110::1/128\nDNS = 10.9.0.1, 2606:4700:4700::1111\nMTU = 1280\n[Peer]\nPublicKey = %s\nAllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = %s\n", b(private), b(public), endpoint)
}

func TestParseProfile(t *testing.T) {
	private, public := keys(t)
	p, err := ParseProfile(profileText(private, public, "engage.cloudflareclient.com:2408"))
	if err != nil {
		t.Fatal(err)
	}
	// IPv4 only: YouTube refuses WARP's IPv6 exits.
	if len(p.addresses) != 1 || p.addresses[0] != netip.MustParseAddr("10.9.0.2") || len(p.dns) != 1 || p.private != hex.EncodeToString(private) {
		t.Errorf("addresses %v, dns %v", p.addresses, p.dns)
	}
	secret := "not-a-key"
	if _, err := ParseProfile("PrivateKey = " + secret); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("a malformed key gave %v", err)
	}
	if _, err := ParseProfile("[Interface]\n"); err == nil {
		t.Error("an empty profile was accepted")
	}
}

// peer is a WireGuard server on this machine, with a web and a DNS server inside the tunnel.
func peer(t *testing.T, private, client []byte) (port string) {
	t.Helper()
	here := netip.MustParseAddr("10.9.0.1")
	stack, network, err := netstack.CreateNetTUN([]netip.Addr{here}, nil, 1280)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(stack, conn.NewStdNetBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(dev.Close)
	if err := dev.IpcSet(fmt.Sprintf("private_key=%x\nlisten_port=0\npublic_key=%x\nallowed_ip=10.9.0.2/32\n", private, client)); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	web, err := network.ListenTCPAddrPort(netip.AddrPortFrom(here, 80))
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(web, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "through the tunnel") }))
	names, err := network.ListenUDPAddrPort(netip.AddrPortFrom(here, 53))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := names.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
			if q := m.Questions[0]; q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class}, Body: &dnsmessage.AResource{A: here.As4()}}}
			}
			if out, err := m.Pack(); err == nil {
				names.WriteTo(out, from)
			}
		}
	}()
	state, _ := dev.IpcGet()
	_, after, _ := strings.Cut(state, "listen_port=")
	port, _, _ = strings.Cut(after, "\n")
	return port
}

func TestExit(t *testing.T) {
	private, public := keys(t)
	serverPrivate, serverPublic := keys(t)
	port := peer(t, serverPrivate, public)
	p, err := ParseProfile(profileText(private, serverPublic, "127.0.0.1:"+port))
	if err != nil {
		t.Fatal(err)
	}
	exit := New(p)
	defer exit.Close()
	client := &http.Client{Transport: &http.Transport{DialContext: exit.DialContext}, Timeout: 10 * time.Second}
	get := func() {
		t.Helper()
		resp, err := client.Get("http://www.youtube.com/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if body, _ := io.ReadAll(resp.Body); string(body) != "through the tunnel" {
			t.Errorf("body %q", body)
		}
	}
	get()
	first := exit.open
	// Closed, as when YouTube refuses its address, it opens again for the next connection.
	exit.Close()
	if exit.open != nil {
		t.Fatal("still open after Close")
	}
	get()
	if exit.open == nil || exit.open == first {
		t.Error("the tunnel was not opened again")
	}
	// Nothing using it: closed.
	client.CloseIdleConnections()
	exit.closeIdle(exit.open)
	if exit.open != nil {
		t.Error("an idle tunnel stayed open")
	}
}

// An address that never answers doesn't hold up one that does.
func TestHandshakeTriesTheNextAddress(t *testing.T) {
	silent, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	private, public := keys(t)
	serverPrivate, serverPublic := keys(t)
	good := "127.0.0.1:" + peer(t, serverPrivate, public)
	p, _ := ParseProfile(profileText(private, serverPublic, silent.LocalAddr().String()))
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), openTimeout)
	defer cancel()
	tun, err := openPeers(ctx, p, []string{silent.LocalAddr().String(), good})
	if err != nil {
		t.Fatal(err)
	}
	tun.Close()
	if took := time.Since(began); took < step || took > 3*time.Second {
		t.Errorf("opened after %v", took)
	}
}

func TestAPeerThatNeverAnswers(t *testing.T) {
	silent, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	private, public := keys(t)
	p, _ := ParseProfile(profileText(private, public, silent.LocalAddr().String()))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := Open(ctx, p); err == nil {
		t.Error("opened a tunnel to nobody")
	}
}

func TestAFailedOpeningIsNotRepeatedAtOnce(t *testing.T) {
	tries := 0
	exit := &Exit{profile: func(context.Context) (*Profile, func(bool), error) { tries++; return nil, nil, errors.New("offline") }}
	for range 3 {
		var op *net.OpError
		if _, err := exit.DialContext(context.Background(), "tcp", "example.invalid:443"); !errors.As(err, &op) || op.Op != "proxyconnect" {
			t.Fatalf("error %v", err)
		}
	}
	if tries != 1 {
		t.Errorf("opened %d times, want 1", tries)
	}
}

// Two processes never use one device; a later one reuses what an earlier one registered.
func TestDevicesAreLockedAndReused(t *testing.T) {
	private, public := keys(t)
	dir := filepath.Join(t.TempDir(), "warp")
	registered := 0
	register := func(context.Context) (string, error) {
		registered++
		return profileText(private, public, "127.0.0.1:1"), nil
	}
	_, first, err := deviceFrom(context.Background(), dir, register)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := deviceFrom(context.Background(), dir, register)
	if err != nil {
		t.Fatal(err)
	}
	if registered != 2 {
		t.Fatalf("%d devices for two at once, want 2", registered)
	}
	first(true)
	_, third, err := deviceFrom(context.Background(), dir, register)
	if err != nil {
		t.Fatal(err)
	}
	if registered != 2 {
		t.Error("a free device was not reused")
	}
	conf := filepath.Join(dir, "device-0.conf")
	if info, err := os.Stat(conf); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("profile %v, %v", info, err)
	}
	// A failure soon after it worked is the network's; long after, the device may be gone.
	third(false)
	if _, err := os.Stat(conf); err != nil {
		t.Error("a device was dropped after one failure")
	}
	old := time.Now().Add(-2 * staleAfter)
	os.Chtimes(conf, old, old)
	_, fourth, _ := deviceFrom(context.Background(), dir, register)
	fourth(false)
	if _, err := os.Stat(conf); err == nil {
		t.Error("a stale device was kept")
	}
	second(true)
	if _, _, err := deviceFrom(context.Background(), dir, func(context.Context) (string, error) { return "", errors.New("offline") }); err == nil {
		t.Error("a failed registration gave a device")
	}
}
