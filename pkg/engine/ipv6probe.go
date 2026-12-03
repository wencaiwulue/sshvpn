package engine

import (
	"context"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// v6ProbeTargets are well-known public IPv6 DNS servers. The probe dials
// them THROUGH the established SSH connection (direct-tcpip), i.e. exactly
// what the tunnel will ask the server to do for v6 flows. Either one
// succeeding proves the server can reach v6 targets; two independent
// targets avoid a single-blocked-endpoint false negative.
var v6ProbeTargets = []string{
	"[2001:4860:4860::8888]:53",  // Google Public DNS
	"[2606:4700:4700::1111]:53",  // Cloudflare DNS
}

// v6ProbeTimeout bounds each probe dial. A no-route-to-host failure returns
// immediately; a silently-dropped network path costs one timeout.
const v6ProbeTimeout = 4 * time.Second

// probeRemoteIPv6 reports whether the SSH server has working IPv6
// connectivity, measured by dialing a public v6 target through the SSH
// connection itself. It does not depend on any remote userspace tools.
func probeRemoteIPv6(ctx context.Context, client *gossh.Client) bool {
	for _, target := range v6ProbeTargets {
		dctx, cancel := context.WithTimeout(ctx, v6ProbeTimeout)
		conn, err := client.DialContext(dctx, "tcp6", target)
		cancel()
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}
