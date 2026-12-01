//go:build android

package dns

import (
	"context"
	"net"

	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
)

// On Android the CLI must not rewrite resolv.conf: GOOS=android also matches
// the `linux` build tag, so dns_linux.go would otherwise be compiled in, but
// /etc/resolv.conf is not writable without root and the app path configures
// DNS via VpnService.Builder instead. Termux/root users configure DNS
// manually. These no-op implementations keep pkg/dns (and the CLI client
// that imports it) compilable for GOOS=android.

// GetDnsServers returns an empty config: local DNS servers are unknown on
// Android, so nothing is merged by Append.
func GetDnsServers(ctx context.Context, device *net.Interface) (*dns.ClientConfig, error) {
	return &dns.ClientConfig{}, nil
}

// SetDnsServers is a no-op: DNS configuration is left to the platform
// (VpnService.Builder or manual setup).
func SetDnsServers(ctx context.Context, config dns.ClientConfig, device *net.Interface) error {
	log.Debug("android: skipping resolv.conf rewrite (configure DNS via the platform)")
	return nil
}
