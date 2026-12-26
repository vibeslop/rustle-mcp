package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/tunnel"
)

// warp registers a free Cloudflare WARP device and prints its WireGuard profile, which
// WIREGUARD_CONFIG takes: a hosted server given one keeps its device across restarts.
func warp() int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	profile, err := tunnel.Register(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rustle: registering with Cloudflare WARP failed: %v\n", err)
		return 1
	}
	fmt.Print(profile)
	return 0
}
