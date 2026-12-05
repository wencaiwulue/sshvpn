// Package engine is the sship data-plane core: SSH dial, remote resolv.conf
// discovery, yamux tunnel, gVisor stack + forwarders. It is agnostic to where
// the TUN endpoint comes from (CLI creates it via /dev/net/tun; Android passes
// a VpnService fd as a net.Conn) and to how DNS is configured (CLI rewrites
// resolv.conf; Android uses VpnService.Builder).
package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/serverinstall"
	"github.com/wencaiwulue/sship/pkg/ssh"
)

// Config is the engine-level config: everything the data plane needs,
// nothing platform-specific (no TUN creation, no local DNS setup).
type Config struct {
	SSH  ssh.SshConfig
	Mode string // "global" | "pac" ("" means "global")
	PAC  string // PAC path or URL when Mode == "pac"
	Port int    // server loopback port (<= 0 → config.DefaultPort)
	MTU  int    // gVisor link MTU (0 → 1500); the CLI passes config.DefaultMTU
	// InstallServer bootstraps the sship server on the remote host over SSH
	// when nothing is listening on the loopback port (--install-server).
	InstallServer bool
	// Version is the client version used to pick the matching server release
	// ("latest" resolves to the newest tag). Only used with InstallServer.
	Version string
}

// Engine drives the sship data plane. Lifecycle:
// Prepare → (caller learns DnsServers, creates the TUN, configures DNS)
// → Start(tunConn) → Done() delivers the terminal error.
//
// If Start is never reached, Close releases the SSH/tunnel resources
// (mirroring the CLI's deferred cleanup).
type Engine struct {
	mu         sync.Mutex
	cfg        Config
	sshClient  *gossh.Client
	session    *yamux.Session
	router     netstack.Router
	directDial netstack.DirectDialer
	dnsServers []string
	// remoteIPv6 reports whether the SSH server itself has working IPv6
	// (a global address AND a default route). Without it, v6 flows through
	// the tunnel can never reach their targets — dual-stack sessions fall
	// back to IPv4-only. Valid after Prepare.
	remoteIPv6 bool
	stack      *stack.Stack
	runCtx     context.Context
	runCancel  context.CancelFunc
	// linkDead closes when either TUN pump goroutine exits: the run
	// loop watches it so a dead TUN link (e.g. Android revoking the
	// VpnService fd) is reported through Done even while the tunnel
	// session is alive.
	linkDead        <-chan struct{}
	done            chan error
	prepared        bool
	started         bool
	closeGeneration uint64

	// OnDNSAnswer is an optional callback invoked for every datagram
	// returning from the tunnel's remote side. The CLI sets it before
	// Start to sniff DNS answers and pin /32 routes to the TUN; Android
	// leaves it nil (full-tunnel routes come from VpnService.Builder).
	OnDNSAnswer func(data []byte)
}

// ErrAlreadyPrepared reports a rejected Prepare on an engine that already
// owns a prepared session. Callers must leave that existing session intact.
var ErrAlreadyPrepared = errors.New("engine already prepared")

// Package-level seams let white-box tests control network progress without
// changing the public configuration API or requiring a test SSH server.
var (
	dialSSHRemote = ssh.DialSshRemote
	remoteRun     = ssh.RemoteRun
	openTunnel    = netstack.DialTunnel
	// probeV6 is a test seam for the IPv6 connectivity probe.
	probeV6 = probeRemoteIPv6
)

// New returns an unconfigured engine.
func New() *Engine { return &Engine{} }

// Prepare establishes everything that does not touch the local network
// config: the SSH connection, the remote resolv.conf, the router and the
// yamux tunnel. It is safe to call Close after a failed or abandoned
// Prepare. A nil SocketProtector means no VPN exists (CLI case) and socket
// protection is skipped.
func (e *Engine) Prepare(ctx context.Context, cfg Config, p SocketProtector) error {
	e.mu.Lock()
	prepared := e.prepared
	closeGeneration := e.closeGeneration
	e.mu.Unlock()
	if prepared {
		return ErrAlreadyPrepared
	}
	if cfg.Mode != "" && cfg.Mode != string(config.ProxyTypeGlobal) && cfg.Mode != string(config.ProxyTypePAC) {
		return fmt.Errorf("invalid mode %q", cfg.Mode)
	}
	if cfg.MTU <= 0 {
		cfg.MTU = 1500
	}
	if cfg.Port <= 0 {
		cfg.Port = config.DefaultPort
	}
	sshCfg := cfg.SSH
	// The engine's own outbound dials (SSH first hop, PAC-direct flows)
	// must bypass the VPN on Android.
	sshCfg.Dialer = NewProtectedDialer(p)

	// 1. SSH connection
	sshClient, err := dialSSHRemote(ctx, &sshCfg, nil)
	if err != nil {
		return classifySshError(err)
	}

	// 1b. optional server bootstrap: nothing listening yet → install + start
	if cfg.InstallServer {
		if err := serverinstall.Ensure(ctx, sshClient, cfg.Port, cfg.Version); err != nil {
			_ = sshClient.Close()
			return fmt.Errorf("install server: %w", err)
		}
	}

	// 2. remote DNS config
	stdout, errout, err := remoteRun(sshClient, "cat /etc/resolv.conf", nil)
	if err != nil {
		_ = sshClient.Close()
		return fmt.Errorf("read remote resolv.conf: %w: %s", err, errout)
	}
	resolvConf, err := dns.ClientConfigFromReader(bytes.NewReader(stdout))
	if err != nil {
		_ = sshClient.Close()
		return fmt.Errorf("parse remote resolv.conf: %w", err)
	}

	// Probe the server's own IPv6 capability by actually DIALING a well-known
	// v6 target THROUGH the established SSH connection — exactly what the
	// tunnel will ask the server to do for v6 flows. No dependency on remote
	// tooling (no `ip`/procfs), no false negatives on minimal systems: a
	// failed dial means the server cannot reach v6 targets, full stop.
	// Common on IPv4-only VPSes; dual-stack sessions then fall back to
	// IPv4-only instead of black-holing v6 flows.
	remoteV6 := probeV6(ctx, sshClient)

	// 3. router (global or PAC)
	router, err := NewRouter(ctx, cfg.Mode, cfg.PAC)
	if err != nil {
		_ = sshClient.Close()
		return err
	}

	// 4. tunnel (single yamux session over one direct-tcpip channel)
	session, err := openTunnel(sshClient, fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		_ = sshClient.Close()
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	// A concurrent Prepare may have completed while this one was dialing.
	// Reject this result and release its resources instead of overwriting the
	// live session and leaking the old one.
	if e.prepared {
		_ = session.Close()
		_ = sshClient.Close()
		return ErrAlreadyPrepared
	}
	// Close increments the generation even when no fields were committed.
	// If teardown won while this Prepare was doing network work, release the
	// local resources instead of publishing a live session after Close.
	if e.closeGeneration != closeGeneration {
		_ = session.Close()
		_ = sshClient.Close()
		return errors.New("engine closed during prepare")
	}
	e.cfg = cfg
	e.sshClient = sshClient
	e.dnsServers = resolvConf.Servers
	e.remoteIPv6 = remoteV6
	e.router = router
	e.session = session
	e.prepared = true
	// direct (PAC DIRECT) dials must bypass the VPN
	e.directDial = protectedDirectDialer(p)
	return nil
}

// DnsServers returns the remote resolv.conf servers, valid after Prepare.
func (e *Engine) DnsServers() []string { return e.dnsServers }

// RemoteIPv6 reports whether the SSH server has working IPv6 connectivity
// (global address + default route), as probed during Prepare.
func (e *Engine) RemoteIPv6() bool { return e.remoteIPv6 }

// Start wires the gVisor stack onto tunConn and starts the run. It is
// non-blocking; Done() delivers the terminal error. tunConn stays owned by
// the caller (the CLI closes it via the listener; Android closes the
// VpnService fd).
func (e *Engine) Start(tunConn net.Conn) error {
	if tunConn == nil {
		return fmt.Errorf("nil tun conn")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.session == nil {
		return fmt.Errorf("Prepare must succeed before Start")
	}
	if e.started {
		return fmt.Errorf("engine already started")
	}
	// The run context must exist before the stack: the TUN link endpoint's
	// pump goroutines watch it to exit on Stop.
	runCtx, runCancel := context.WithCancel(context.Background())
	if e.cfg.MTU <= 0 {
		e.cfg.MTU = 1500
	}
	// 7. gVisor stack (create first, then attach handlers — the forwarder
	// constructors need the stack, so handler wiring happens after creation)
	s, linkDead, err := newStack(runCtx, tunConn, uint32(e.cfg.MTU))
	if err != nil {
		runCancel()
		return err
	}
	e.stack = s
	e.runCtx = runCtx
	e.runCancel = runCancel
	e.linkDead = linkDead
	e.done = make(chan error, 1)
	e.started = true

	dialer := func(ctx context.Context) (net.Conn, error) { return e.session.Open() }
	// DNS-answer route pinning is CLI-only (Android is full-tunnel via
	// VpnService.Builder); the CLI sets OnDNSAnswer before Start.
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, netstack.TCPForwarder(s, e.router, dialer, e.directDial))
	s.SetTransportProtocolHandler(udp.ProtocolNumber, netstack.UDPForwarder(s, e.router, dialer, e.directDial, e.OnDNSAnswer))
	safeGo(func() { s.Wait() })

	// 8. deliver the terminal error, then tear the data plane down. The
	// deferred recover converts a panic in this goroutine into a done error
	// (spec: an engine panic must surface via Done, never crash the app).
	safeGo(func() { e.done <- e.run() })
	return nil
}

// run blocks until the run context is canceled, the tunnel dies, or the TUN
// link dies, then closes the stack, the tunnel session and the SSH
// connection. Stack.Close aborts the transport endpoints, which completes
// the forwarder handlers and closes the sockets they dialed for each flow;
// it does NOT remove the NIC or close the link endpoint. The TUN device
// itself is owned by the caller.
func (e *Engine) run() (result error) {
	defer func() {
		if r := recover(); r != nil {
			result = fmt.Errorf("engine panic: %v", r)
		}
	}()
	// Cancel on every exit path — not just ctx.Done — so the TUN link
	// endpoint's pumps and anything else watching runCtx always observe
	// teardown. Done() semantics are unchanged (result is set by select).
	defer e.runCancel()
	select {
	case <-e.runCtx.Done():
		result = e.runCtx.Err()
	case <-e.session.CloseChan():
		result = fmt.Errorf("tunnel closed")
	case <-e.linkDead:
		// The pumps also exit on run-context cancellation, so a normal
		// Stop closes linkDead too. Distinguish: with the context still
		// live the link died on its own (e.g. the VpnService fd revoked
		// while the tunnel lives) and that is the terminal error; with
		// the context canceled this is just the Stop teardown and the
		// result stays context.Canceled.
		select {
		case <-e.runCtx.Done():
			result = e.runCtx.Err()
		default:
			result = fmt.Errorf("link closed")
		}
	}
	e.stack.Close()
	_ = e.session.Close()
	_ = e.sshClient.Close()
	return result
}

// Done returns the run result: nil channel before Start, then exactly one
// error (context.Canceled after Stop, "tunnel closed" on tunnel death,
// "link closed" on TUN link death, or an engine panic).
func (e *Engine) Done() <-chan error { return e.done }

// Stop cancels the run context; Done() then fires and the data plane is torn
// down.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel := e.runCancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Close releases the engine's resources when Start was never (successfully)
// called — the abandoned-Prepare path. The unstarted engine may then be
// Prepared again. After Start the Done() watcher owns teardown, Close is a
// no-op, and the started engine remains terminal.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Invalidate every in-flight Prepare before inspecting committed fields.
	// A later retry captures the new generation, so Close used as cleanup
	// after an ordinary failed Prepare does not poison that retry.
	e.closeGeneration++
	if e.started {
		return
	}
	e.prepared = false
	if e.session != nil {
		_ = e.session.Close()
		e.session = nil
	}
	if e.sshClient != nil {
		_ = e.sshClient.Close()
		e.sshClient = nil
	}
}

// safeGo runs fn on a new goroutine, converting a panic into a log line
// instead of crashing the process. gVisor-internal goroutines (the forwarder
// handlers it spawns from its dispatch loop) are out of our reach; the
// recovers here cover the goroutines the engine owns.
func safeGo(fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Errorf("engine goroutine panic: %v", r)
			}
		}()
		fn()
	}()
}

// protectedDirectDialer returns the DirectDialer for PAC-direct flows: the
// engine's protected dialer, so direct flows bypass the VPN on Android. A
// nil protector means no VPN exists (CLI case): nil is returned so the
// forwarders keep the default net.DialTimeout direct dialing — byte-equal
// to the pre-engine CLI.
func protectedDirectDialer(p SocketProtector) netstack.DirectDialer {
	if p == nil {
		return nil
	}
	d := NewProtectedDialer(p)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
}

// classifySshError maps pkg/ssh dial/handshake errors to the user-facing
// "ssh dial" class (same message the CLI produced before the split).
func classifySshError(err error) error {
	return fmt.Errorf("ssh dial: %w", err)
}
