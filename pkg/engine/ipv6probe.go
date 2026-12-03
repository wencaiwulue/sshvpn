package engine

import (
	"context"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// v6ProbeTargets are well-known public IPv6 DNS providers, contacted over
// TCP/443 (more universally reachable than port 53). The probe dials them
// THROUGH the established SSH connection (direct-tcpip), i.e. exactly what
// the tunnel will ask the server to do for v6 flows. Two independent targets
// avoid a single-blocked-endpoint false negative. Privacy note: each connect
// makes one short TCP connection from the server to these public services,
// which reveals the server's IP to them (standard connectivity probing).
var v6ProbeTargets = []string{
	"[2001:4860:4860::8888]:443", // Google Public DNS
	"[2606:4700:4700::1111]:443", // Cloudflare DNS
}

// v6ProbeTimeout bounds the whole probe. A no-route-to-host failure returns
// immediately; a silently-dropped path costs one timeout.
const v6ProbeTimeout = 4 * time.Second

// probeRemoteIPv6 reports whether the SSH server has working IPv6
// connectivity, measured by dialing public v6 targets through the SSH
// connection itself. The two dials run CONCURRENTLY and the first success
// wins (cancelling the other), so a healthy server answers in milliseconds
// and the worst case is a single timeout.
func probeRemoteIPv6(ctx context.Context, client *gossh.Client) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan bool, len(v6ProbeTargets))
	for _, target := range v6ProbeTargets {
		go func(target string) {
			dctx, dcancel := context.WithTimeout(ctx, v6ProbeTimeout)
			conn, err := client.DialContext(dctx, "tcp6", target)
			dcancel()
			results <- err == nil
			if err == nil {
				_ = conn.Close()
			}
		}(target)
	}

	for range v6ProbeTargets {
		if <-results {
			return true // cancels the in-flight dial via defer cancel()
		}
	}
	return false
}
