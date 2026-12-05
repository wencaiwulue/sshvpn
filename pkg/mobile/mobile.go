// Package mobile is the gomobile binding surface for the Android app.
// It is intentionally narrow: MobileConfig in, DNS servers / events out.
// gomobile cannot bind function types — callbacks are interfaces, and
// integer fds are int32 to map to Java int.
//
// Everything the Kotlin side can call lives here; it must stay free of
// Go-isms gomobile can't translate. The rules that bite here (verified
// against the generated stubs, gobind -lang=java):
//   - struct parameters must be POINTERS (*MobileConfig); struct values
//     make gobind silently skip the whole method;
//   - only []byte slices bind ([]string does not) — hence DNS servers
//     cross the boundary as a comma-joined string;
//   - error-only returns become Java `throws Exception` on both bound
//     methods and bound interface implementations.
package mobile

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"

	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/tun"
)

// MobileConfig is the app-facing config (plain fields only, for gomobile).
// Mirrors the profile fields the app stores.
type MobileConfig struct {
	Addr       string
	User       string
	Password   string
	Keyfile    string
	HostKeyPin string // SHA256 fingerprint; empty enables first-use capture
	Mode       string // "global" | "pac"
	Pac        string
	Port       int32
	// Stack selects the IP version on the VPN interface: "dual" (default),
	// "ipv4" or "ipv6". The VpnService.Builder applies it; the engine's
	// gVisor stack always registers both protocols.
	Stack string
	// InstallServer bootstraps the sship server on the remote host over SSH when
	// nothing is listening on the loopback port (profile toggle).
	InstallServer bool
	// Version selects the matching server release for InstallServer.
	Version string
	// MTU is the gVisor link MTU (0 → 1500). Set it to the same value the
	// app gave VpnService.Builder.setMtu: frames larger than the device MTU are
	// dropped silently by the kernel. The TUN device MTU itself is the
	// mtu parameter of Start, passed through unchanged.
	MTU int32
}

// SocketProtector excludes sockets from the VPN. Implemented on the Kotlin
// side as VpnService.protect(fd). int32 maps to Java int.
type SocketProtector interface {
	Protect(fd int32) error
}

// EventListener receives lifecycle callbacks on the Kotlin side. The
// methods are invoked from a mobile-owned goroutine, so implementations
// must be thread-safe (Kotlin side should hop to a main-thread handler).
type EventListener interface {
	OnConnected()
	OnDisconnected(reason string)
}

// coreEngine is the mobile wrapper's test seam. Production always uses
// *engine.Engine; tests can exercise wrapper lifecycle decisions without an
// external SSH server or a kernel TUN device.
type coreEngine interface {
	Prepare(context.Context, engine.Config, engine.SocketProtector) (engine.Info, error)
	Start(engine.Runtime) error
	Done() <-chan struct{}
	Wait() error
	Close() error
}

// Engine adapts pkg/engine to the gomobile surface. One Engine per VPN
// session; Stop is terminal (create a new Engine for a reconnect).
type Engine struct {
	eng    coreEngine
	config engine.Config

	fingerprintMu      sync.RWMutex
	hostKeyFingerprint string
	remoteIPv6         bool

	ctx    context.Context
	cancel context.CancelFunc

	eventsMu sync.Mutex
	events   *lifecycle.Actor
}

// NewEngine is the gomobile constructor. The created context scopes the
// whole session: it is passed to engine.Prepare (so an in-progress SSH dial
// is aborted by Stop) and canceled on Stop.
func NewEngine() *Engine {
	InstallLogHook()
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		eng:    engine.New(),
		ctx:    ctx,
		cancel: cancel,
	}
}

// protectorAdapter widens the mobile int32-fd interface to engine's int-fd
// one (gomobile cannot bind Go function or interface conversions itself).
type protectorAdapter struct {
	p SocketProtector
}

func (a protectorAdapter) Protect(fd int) error {
	return a.p.Protect(int32(fd))
}

// Prepare dials SSH, reads the remote DNS config and opens the yamux
// tunnel. Returns the remote DNS servers as a comma-separated string for
// VpnService.Builder (gomobile cannot bind []string, only []byte). A nil
// protector is accepted (non-Android callers) and skips protection. cfg
// must be a *MobileConfig: a struct value parameter makes gobind skip the
// method entirely.
func (e *Engine) Prepare(cfg *MobileConfig, p SocketProtector) (string, error) {
	if cfg == nil {
		return "", errors.New("mobile: nil config")
	}
	e.config = engine.Config{
		SSH: ssh.SshConfig{
			Addr:     cfg.Addr,
			User:     cfg.User,
			Password: cfg.Password,
			Keyfile:  cfg.Keyfile,
			HostKeyCallback: &ssh.HostKeyCallbackConfig{
				Callback: e.hostKeyCallback(cfg.HostKeyPin),
			},
		},
		Mode: cfg.Mode,
		PAC:  cfg.Pac,
		Port: int(cfg.Port),
		// 0 or negative → the engine's 1500 default (engine.Prepare).
		MTU: int(cfg.MTU),
	}
	var prot engine.SocketProtector
	if p != nil {
		prot = protectorAdapter{p: p}
	}
	info, err := e.eng.Prepare(e.ctx, e.config, prot)
	if err != nil {
		return "", err
	}
	e.fingerprintMu.Lock()
	e.remoteIPv6 = info.RemoteIPv6
	e.fingerprintMu.Unlock()
	return androidDNSServers(info.DNSServers)
}

// hostKeyCallback implements the app's per-profile trust-on-first-use policy.
// An empty pin accepts and captures the first key; a configured pin accepts
// only that exact SHA256 fingerprint.
func (e *Engine) hostKeyCallback(pin string) gossh.HostKeyCallback {
	return func(hostname string, _ net.Addr, key gossh.PublicKey) error {
		fingerprint := gossh.FingerprintSHA256(key)
		if pin != "" && fingerprint != pin {
			return fmt.Errorf("SSH host key changed for %s: received %s, pinned %s; clear the host key pin in the profile editor to trust the new key", hostname, fingerprint, pin)
		}
		e.fingerprintMu.Lock()
		e.hostKeyFingerprint = fingerprint
		e.fingerprintMu.Unlock()
		return nil
	}
}

// HostKeyFingerprint returns the accepted key's SHA256 fingerprint after a
// successful Prepare. Kotlin persists it for an initially unpinned profile.
func (e *Engine) HostKeyFingerprint() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.hostKeyFingerprint
}

// RemoteIPv6 reports the snapshot returned by Prepare.
func (e *Engine) RemoteIPv6() bool {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.remoteIPv6
}

// androidDNSServers filters addresses that would resolve on the phone itself
// rather than on the SSH server.
func androidDNSServers(servers []string) (string, error) {
	usable := make([]string, 0, len(servers))
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if ip := net.ParseIP(server); ip != nil && ip.IsLoopback() {
			continue
		}
		usable = append(usable, server)
	}
	if len(usable) == 0 {
		return "", errors.New("remote DNS is loopback-only (e.g. systemd-resolved 127.0.0.53); configure a real upstream resolver on the server")
	}
	return strings.Join(usable, ","), nil
}

// newFileConn is a test seam for proving Start's ownership contract without
// requiring a kernel TUN device in unit tests.
var newFileConn = tun.NewFileConn

// Start converts the VpnService fd into a TUN conn and runs the engine.
// The caller must detach its ParcelFileDescriptor immediately before this
// call. Go consumes the original fd on every path: NewFileConn closes it if
// device construction fails, and the first core Start call owns conn afterward.
func (e *Engine) Start(fd int32, mtu int32, l EventListener) error {
	if fd < 0 {
		return fmt.Errorf("invalid tun fd %d", fd)
	}
	conn, err := newFileConn(int(fd), int(mtu))
	if err != nil {
		return err
	}
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	if err := e.eng.Start(engine.Runtime{TUN: conn}); err != nil {
		if errors.Is(err, engine.ErrAlreadyStarted) {
			return errors.Join(err, conn.Close())
		}
		return err
	}
	e.startEventsLocked(l)
	return nil
}

// startEventsLocked publishes the event actor while eventsMu excludes Stop.
func (e *Engine) startEventsLocked(listener EventListener) {
	// Publish OnConnected before Start returns. The inner defer releases Start
	// even if a listener panics; the event Actor retains panic recovery.
	connected := make(chan struct{})
	e.events = lifecycle.Start(context.Background(), "mobile-events", func(context.Context, *lifecycle.Actor) error {
		func() {
			defer close(connected)
			if listener != nil {
				listener.OnConnected()
			}
		}()
		<-e.eng.Done()
		if listener != nil {
			reason := "stopped"
			if err := e.eng.Wait(); err != nil {
				reason = err.Error()
			}
			listener.OnDisconnected(reason)
		}
		return nil
	})
	<-connected
}

// Stop synchronously terminates the session, joins core teardown, and waits
// for the serialized event actor to publish its terminal callback.
func (e *Engine) Stop() error {
	e.cancel()
	result := e.eng.Close()
	e.eventsMu.Lock()
	events := e.events
	e.eventsMu.Unlock()
	if events != nil {
		result = errors.Join(result, events.Wait())
	}
	return result
}

// GetLogs returns the last ringSize log lines (engine + app via logrus).
func (e *Engine) GetLogs() string { return GetLogs() }

// GetLogs returns the ring buffer contents as newline-terminated lines.
func GetLogs() string {
	ringMu.Lock()
	defer ringMu.Unlock()
	return joinRing()
}
