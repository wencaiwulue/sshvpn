package client

import (
	"context"
	"net"
	"sync"

	"github.com/miekg/dns"

	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
	"github.com/wencaiwulue/sship/pkg/engine"
)

type dnsGuard struct {
	config dns.ClientConfig
	device *net.Interface
	once   sync.Once
	err    error
}

var (
	appendDNS = pkgdns.Append
	removeDNS = pkgdns.Remove
)

func newDNSGuard(ctx context.Context, servers []string, device *net.Interface) (*dnsGuard, error) {
	config := dns.ClientConfig{Servers: append([]string(nil), servers...)}
	if err := appendDNS(ctx, config, device); err != nil {
		return nil, err
	}
	return &dnsGuard{config: config, device: device}, nil
}

func (g *dnsGuard) Restore() error {
	g.once.Do(func() {
		g.err = removeDNS(context.Background(), g.config, g.device)
	})
	return g.err
}

var _ engine.NetworkGuard = (*dnsGuard)(nil)
