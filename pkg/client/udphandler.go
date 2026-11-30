package client

import (
	"net"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/libp2p/go-netroute"
	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sshvpn/pkg/tun"
)

// newDNSAnswerRouter returns a callback that adds /32 routes for IPs seen in
// DNS answers, so subsequent connections to those domains go via the TUN.
func newDNSAnswerRouter(tunName string) func(data []byte) {
	r, err := netroute.New()
	if err != nil {
		log.Errorf("netroute: %v", err)
		return func([]byte) {}
	}
	return func(data []byte) {
		packet := gopacket.NewPacket(data, layers.LayerTypeDNS, gopacket.Default)
		dns, ok := packet.ApplicationLayer().(*layers.DNS)
		if !ok {
			return
		}
		for _, answer := range dns.Answers {
			if answer.IP == nil {
				continue
			}
			log.Debugf("DNS: %s -> %s", answer.Name, answer.IP)
			iface, _, _, err := r.Route(answer.IP)
			if err == nil && tunName == iface.Name {
				continue
			}
			mask := net.CIDRMask(32, 32)
			if answer.IP.To4() == nil {
				mask = net.CIDRMask(128, 128)
			}
			if err := tun.AddRoutes(tunName, tun.Route{
				Dst: net.IPNet{IP: answer.IP, Mask: mask},
			}); err != nil {
				log.Warnf("add route %s: %v", answer.IP, err)
			}
		}
	}
}
