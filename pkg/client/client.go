package client

import (
	"context"
	"fmt"
	"net"

	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/config"
	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/tun"
	"github.com/wencaiwulue/sship/pkg/util"
)

// Connect brings up the VPN: engine.Prepare (SSH, remote DNS, router,
// tunnel) → TUN + local DNS (CLI bootstrap) → engine.Start (gVisor stack +
// forwarders) → wait for ctx or tunnel death.
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	e := engine.New()

	// 1-4. SSH connection, remote resolv.conf, router, yamux tunnel
	if err := e.Prepare(ctx, engine.Config{
		SSH:  cfg.SSH,
		Mode: cfg.Mode,
		PAC:  cfg.PAC,
		Port: cfg.Port,
		// gVisor link MTU. The endpoint now takes its MTU from the
		// config instead of hard-coding the constant, so the CLI must
		// pass it explicitly to keep the pre-engine value (1451) — the
		// TUN device itself is still created at 1500 below.
		MTU: config.DefaultMTU,
		// --install-server: bootstrap the server on the remote host if it
		// isn't running yet; Version selects the matching release asset.
		InstallServer: cfg.InstallServer,
		Version:       cfg.Version,
	}, nil); err != nil {
		return err
	}
	// Release the SSH connection and tunnel if the CLI bootstrap below
	// fails before Start (after Start the engine's Done() watcher owns
	// teardown and Close is a no-op).
	defer e.Close()

	// 5. TUN device with routes for extra CIDRs and remote DNS servers
	// IPv6 capability fallback: if the server itself has no IPv6, dual-stack
	// silently degrades to IPv4-only (instead of black-holing v6 flows), and
	// an explicit ipv6-only request is rejected as unworkable.
	if !e.RemoteIPv6() {
		switch cfg.Stack {
		case string(config.DualStack):
			log.Warnf("server has no IPv6 connectivity; using IPv4 only")
			cfg.Stack = string(config.SingleStackIPv4)
		case string(config.SingleStackIPv6):
			return fmt.Errorf("server has no IPv6 connectivity; ipv6-only mode cannot work")
		}
	}
	resolvConf := dnsConfigFromEngine(e)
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

	// 7. gVisor stack + forwarders run in the engine. DNS-answer route
	// pinning is CLI-only (Android is full-tunnel via VpnService.Builder);
	// it must be set before Start, which passes it to the UDP forwarder.
	e.OnDNSAnswer = newDNSAnswerRouter(device.Name)
	if err := e.Start(tunConn); err != nil {
		return err
	}

	log.Infof("sship is up, press ctrl-c to stop")

	// 8. block until ctx done or tunnel death
	select {
	case <-ctx.Done():
		e.Stop()
		return ctx.Err()
	case err := <-e.Done():
		return err
	}
}

// dnsConfigFromEngine rebuilds the miekg ClientConfig consumed by the CLI
// bootstrap. Only Servers is read (by buildTunConf and pkgdns.Append/Remove);
// the engine is the single source of the remote resolv.conf now.
func dnsConfigFromEngine(e *engine.Engine) *dns.ClientConfig {
	return &dns.ClientConfig{Servers: e.DnsServers()}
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
