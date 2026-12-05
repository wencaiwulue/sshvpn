package engine

import (
	"context"
	"fmt"
	"net"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/mode"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

// NewRouter returns the flow router for a proxy mode: "pac" loads the PAC
// from path-or-URL, anything else ("", "global") routes every flow through
// the tunnel.
func NewRouter(ctx context.Context, proxyMode string, pac string) (netstack.Router, error) {
	switch proxyMode {
	case string(config.ProxyTypePAC):
		p, err := mode.Load(ctx, pac)
		if err != nil {
			return nil, fmt.Errorf("load PAC: %w", err)
		}
		return pacRouter{pac: p}, nil
	default:
		return globalRouter{}, nil
	}
}

// Both types below implement netstack.Router (defined in
// pkg/netstack/forwarder.go): Route(target) returns direct=true to dial the
// target locally, direct=false to send the flow through the tunnel.

type globalRouter struct{}

func (globalRouter) Route(ctx context.Context, _ string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// pacRouter consults the PAC file. On Decide error it warns and tunnels.
type pacRouter struct {
	pac *mode.PAC
}

func (p pacRouter) Route(ctx context.Context, target string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		host = target
	}
	direct, err := p.pac.Decide(host)
	if err != nil {
		log.Warnf("PAC decide for %s failed (%v), tunneling this flow", host, err)
		return false, nil
	}
	return direct, ctx.Err()
}

var (
	_ netstack.Router = globalRouter{}
	_ netstack.Router = pacRouter{}
)
