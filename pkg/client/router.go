package client

import (
	"net"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sshvpn/pkg/mode"
	"github.com/wencaiwulue/sshvpn/pkg/netstack"
)

// Both types below implement netstack.Router (defined in
// pkg/netstack/forwarder.go): Route(target) returns direct=true to dial the
// target locally, direct=false to send the flow through the tunnel.

type globalRouter struct{}

func (globalRouter) Route(string) (bool, error) { return false, nil }

// pacRouter consults the PAC file. On Decide error it warns and tunnels.
type pacRouter struct {
	pac *mode.PAC
}

func (p pacRouter) Route(target string) (bool, error) {
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		host = target
	}
	direct, err := p.pac.Decide(host)
	if err != nil {
		log.Warnf("PAC decide for %s failed (%v), tunneling this flow", host, err)
		return false, nil
	}
	return direct, nil
}

var (
	_ netstack.Router = globalRouter{}
	_ netstack.Router = pacRouter{}
)
