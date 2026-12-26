package tunnel

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// Cloudflare's WARP app registers devices here; wgcf tracks the version the app sends.
const (
	warpAPI     = "https://api.cloudflareclient.com/v0a5641/reg"
	warpVersion = "a-6.38.9-5641"
)

// maxDevices bounds the WARP devices one machine keeps, and so the processes that can have
// a tunnel open at once.
const maxDevices = 16

// staleAfter: a device that hasn't connected for this long and fails is registered anew;
// sooner, the network is the likelier cause.
const staleAfter = 24 * time.Hour

// WARP is an exit through Cloudflare WARP. The first connection registers a free device,
// kept in dir for later runs. Two processes can't share one: WireGuard answers a key wherever
// it last spoke from, so each would cut the other off. A process therefore locks the device
// it uses, and one that finds them all taken registers another.
func WARP(dir string) *Exit {
	return &Exit{profile: func(ctx context.Context) (*Profile, func(bool), error) { return deviceFrom(ctx, dir, Register) }}
}

func deviceFrom(ctx context.Context, dir string, register func(context.Context) (string, error)) (*Profile, func(bool), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	for i := range maxDevices {
		name := filepath.Join(dir, "device-"+strconv.Itoa(i))
		held, err := os.OpenFile(name+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, nil, err
		}
		if lock(held) != nil {
			held.Close()
			continue
		}
		release := func(opened bool) {
			now := time.Now()
			if opened {
				_ = os.Chtimes(name+".conf", now, now)
			} else if info, err := os.Stat(name + ".conf"); err == nil && now.Sub(info.ModTime()) > staleAfter {
				os.Remove(name + ".conf")
			}
			held.Close()
		}
		if text, err := os.ReadFile(name + ".conf"); err == nil {
			if p, err := ParseProfile(string(text)); err == nil {
				return p, release, nil
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		text, err := register(ctx)
		cancel()
		var p *Profile
		if err == nil {
			p, err = ParseProfile(text)
		}
		if err != nil {
			held.Close()
			return nil, nil, fmt.Errorf("registering with Cloudflare WARP failed: %w", err)
		}
		// WriteAtomic's files are private to the user, as a key must be.
		_ = rustle.WriteAtomic(name+".conf", []byte(text))
		return p, release, nil
	}
	return nil, nil, errors.New("every WARP device on this machine is in use")
}

// Register registers a free WARP device and returns its WireGuard profile.
func Register(ctx context.Context) (string, error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{
		"key": base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), "tos": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"model": "rustle-mcp", "locale": "en_US", "key_type": "curve25519", "tunnel_type": "wireguard",
		"fcm_token": "", "install_id": "", "serial_number": "",
	})
	response, err := fetch.Get(fetch.Outside(ctx), warpAPI, fetch.Options{Method: "POST", Body: body, What: "Cloudflare", Limit: 1 << 20, Timeout: 10 * time.Second,
		Headers: map[string]string{"Content-Type": "application/json; charset=UTF-8", "User-Agent": "1.1.1.1/6.38.9-5641 (Android 16.0.0)", "CF-Client-Version": warpVersion}})
	if err != nil {
		return "", err
	}
	var device struct {
		Config struct {
			Peers []struct {
				PublicKey string `json:"public_key"`
				Endpoint  struct {
					Host string `json:"host"`
				} `json:"endpoint"`
			} `json:"peers"`
			Interface struct {
				Addresses struct {
					V4 string `json:"v4"`
					V6 string `json:"v6"`
				} `json:"addresses"`
			} `json:"interface"`
		} `json:"config"`
	}
	if json.Unmarshal(response.Body, &device) != nil || len(device.Config.Peers) == 0 || device.Config.Interface.Addresses.V4 == "" {
		return "", fmt.Errorf("Cloudflare's answer has no WireGuard peer")
	}
	peer := device.Config.Peers[0]
	endpoint := peer.Endpoint.Host
	if _, _, err := net.SplitHostPort(endpoint); err != nil {
		endpoint = "engage.cloudflareclient.com:2408"
	}
	address := device.Config.Interface.Addresses.V4 + "/32"
	if v6 := device.Config.Interface.Addresses.V6; v6 != "" {
		address += ", " + v6 + "/128"
	}
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s
DNS = 1.1.1.1, 1.0.0.1
MTU = 1280
[Peer]
PublicKey = %s
AllowedIPs = 0.0.0.0/0, ::/0
Endpoint = %s
`, base64.StdEncoding.EncodeToString(key.Bytes()), address, peer.PublicKey, endpoint), nil
}
