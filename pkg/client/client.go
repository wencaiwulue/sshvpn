package client

import (
	"bytes"
	"context"
	"fmt"
	"net"

	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/config"
	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
	"github.com/wencaiwulue/sship/pkg/mode"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/tun"
	"github.com/wencaiwulue/sship/pkg/util"
)

// Connect brings up the VPN: SSH dial -> tunnel -> TUN -> gVisor stack.
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	// 1. SSH connection
	sshClient, err := ssh.DialSshRemote(ctx, &cfg.SSH, nil)
	if err != nil {
		return fmt.Errorf("ssh dial: %w", err)
	}
	defer sshClient.Close()

	// 2. remote DNS config
	resolvConf, err := getDnsConfig(sshClient)
	if err != nil {
		return err
	}

	// 3. router (global or PAC)
	var router netstack.Router
	switch cfg.Mode {
	case string(config.ProxyTypePAC):
		pac, err := mode.Load(cfg.PAC)
		if err != nil {
			return fmt.Errorf("load PAC: %w", err)
		}
		router = pacRouter{pac: pac}
	default:
		router = globalRouter{}
	}

	// 4. tunnel (single yamux session over one direct-tcpip channel)
	session, err := netstack.DialTunnel(sshClient, fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return err
	}
	defer session.Close()
	dialer := func(ctx context.Context) (net.Conn, error) { return session.Open() }

	// 5. TUN device with routes for extra CIDRs and remote DNS servers
	tunConf, err := buildTunConf(cfg, resolvConf)
	if err != nil {
		return err
	}
	listener, err := tun.Listener(tunConf)
	if err != nil {
		return err
	}
	defer listener.Close()
	tunConn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer tunConn.Close()
	device, err := util.GetTunDevice(listener.Addr().(*net.IPAddr).IP)
	if err != nil {
		return err
	}

	// 6. DNS
	if err := pkgdns.Append(ctx, *resolvConf, device); err != nil {
		return err
	}
	defer func() {
		if err := pkgdns.Remove(context.Background(), *resolvConf, device); err != nil {
			log.Error(err)
		}
	}()

	// 7. gVisor stack (create first, then attach handlers — the forwarder
	// constructors need the stack, so handler wiring happens after creation)
	endpoint := tun.NewTunEndpoint(ctx, tunConn, uint32(tunConf.MTU))
	s, err := NewStack(ctx, endpoint)
	if err != nil {
		return err
	}
	// Close the stack on exit. Stack.Close aborts the transport endpoints,
	// which completes the forwarder handlers and closes the sockets they
	// dialed for each flow; it does NOT remove the NIC or close the link
	// endpoint. The TUN device itself is closed by the listener/tunConn
	// defers above.
	defer s.Close()
	onAnswer := newDNSAnswerRouter(device.Name)
	// nil DirectDialer: the CLI keeps the default local dialing
	// (net.DialTimeout); the Android engine injects a protected dialer.
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, netstack.TCPForwarder(s, router, dialer, nil))
	s.SetTransportProtocolHandler(udp.ProtocolNumber, netstack.UDPForwarder(s, router, dialer, nil, onAnswer))
	go s.Wait()

	log.Infof("sship is up, press ctrl-c to stop")

	// 8. block until ctx done or tunnel death
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-session.CloseChan():
		return fmt.Errorf("tunnel closed")
	}
}

// buildTunConf builds the TUN device config: addresses per stack setting,
// routes for the configured extra CIDRs and /32 routes for the remote DNS
// servers.
func buildTunConf(cfg *config.ClientConfig, resolvConf *dns.ClientConfig) (tun.Config, error) {
	var routes []tun.Route
	for _, r := range cfg.ExtraCIDR {
		_, c, err := net.ParseCIDR(r)
		if err != nil {
			return tun.Config{}, fmt.Errorf("invalid cidr %s: %v", r, err)
		}
		routes = append(routes, tun.Route{Dst: *c})
	}
	for _, server := range resolvConf.Servers {
		ip := net.ParseIP(server)
		if ip == nil {
			continue
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		routes = append(routes, tun.Route{Dst: net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}})
	}
	c := tun.Config{
		MTU:    1500,
		Routes: routes,
	}
	ipv4 := net.ParseIP("223.253.0.1")
	ipv6 := net.ParseIP("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888")
	addr4 := (&net.IPNet{IP: ipv4, Mask: net.CIDRMask(32, 32)}).String()
	addr6 := (&net.IPNet{IP: ipv6, Mask: net.CIDRMask(128, 128)}).String()
	switch cfg.Stack {
	case string(config.SingleStackIPv4):
		c.Addr = addr4
	case string(config.SingleStackIPv6):
		c.Addr6 = addr6
	default:
		c.Addr = addr4
		c.Addr6 = addr6
	}
	return c, nil
}

// getDnsConfig reads and parses the remote host's /etc/resolv.conf.
func getDnsConfig(sshClient *gossh.Client) (*dns.ClientConfig, error) {
	stdout, errout, err := ssh.RemoteRun(sshClient, "cat /etc/resolv.conf", nil)
	if err != nil {
		return nil, fmt.Errorf("read remote resolv.conf: %w: %s", err, errout)
	}
	resolvConf, err := dns.ClientConfigFromReader(bytes.NewReader(stdout))
	if err != nil {
		return nil, fmt.Errorf("parse remote resolv.conf: %w", err)
	}
	return resolvConf, nil
}
