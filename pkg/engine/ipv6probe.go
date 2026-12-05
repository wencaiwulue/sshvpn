package engine

import (
	"context"
	"errors"
	"net"
	"sync"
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

// ipv6Dial is the probe's network boundary, kept separate so tests can prove
// that a canceled loser has actually returned before the probe returns.
var ipv6Dial = func(ctx context.Context, client *gossh.Client, network, target string) (net.Conn, error) {
	return client.DialContext(ctx, network, target)
}

type ipv6ProbeResult struct {
	connected bool
	err       error
}

// probeRemoteIPv6 reports whether the SSH server has working IPv6
// connectivity, measured by dialing public v6 targets through the SSH
// connection itself. Network refusal and timeout are ordinary negative
// capability results; a probe panic is returned as a terminal PanicError.
// The two dials run CONCURRENTLY and the first success wins (cancelling the
// other), and both probe goroutines are joined before returning.
func probeRemoteIPv6(ctx context.Context, client *gossh.Client) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan ipv6ProbeResult, len(v6ProbeTargets))
	var workers sync.WaitGroup
	for _, target := range v6ProbeTargets {
		workers.Add(1)
		go func(target string) {
			defer workers.Done()
			result := ipv6ProbeResult{}
			defer func() {
				if value := recover(); value != nil {
					result.connected = false
					result.err = newPanicError("ipv6-probe", value)
				}
				results <- result
			}()
			dctx, dcancel := context.WithTimeout(ctx, v6ProbeTimeout)
			defer dcancel()
			conn, err := ipv6Dial(dctx, client, "tcp6", target)
			result.connected = err == nil
			if err == nil {
				_ = conn.Close()
			}
		}(target)
	}

	connected := false
	var probeErr error
	for range v6ProbeTargets {
		result := <-results
		if result.err != nil {
			probeErr = errors.Join(probeErr, result.err)
			cancel()
			continue
		}
		if result.connected {
			connected = true
			cancel()
		}
	}
	workers.Wait()
	if probeErr != nil {
		return false, probeErr
	}
	return connected, nil
}
