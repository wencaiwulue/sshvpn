package engine

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/ssh"
)

func TestPrepareFailuresClassify(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"unreachable", Config{SSH: ssh.SshConfig{Addr: "127.0.0.1:1", User: "u", Password: "p"}, Port: 56788, MTU: 1500}},
		{"bad mode", Config{SSH: ssh.SshConfig{Addr: "127.0.0.1:1", User: "u", Password: "p"}, Mode: "bogus", Port: 56788}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := New()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := e.Prepare(ctx, c.cfg, nil)
			if err == nil {
				t.Fatalf("%s: expected error", c.name)
			}
			if e.DnsServers() != nil {
				t.Fatalf("%s: DnsServers must stay nil on failed Prepare", c.name)
			}
		})
	}
}

func TestPrepareRetryAfterFailure(t *testing.T) {
	e := New()
	cfg := Config{SSH: ssh.SshConfig{Addr: "127.0.0.1:1", User: "u", Password: "p"}, Port: 56788}
	prepare := func() error {
		// Each attempt needs its own live deadline: reusing the first context
		// could make the retry pass merely because that context had expired.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return e.Prepare(ctx, cfg, nil)
	}

	firstErr := prepare()
	if !errors.Is(firstErr, ssh.ErrSSHConnect) {
		t.Fatalf("first Prepare error = %v, want an SSH unreachable/dial error", firstErr)
	}
	// Match the mobile wrapper's genuine-failure cleanup. This must not
	// poison a later retry on the same engine.
	e.Close()
	secondErr := prepare()
	if secondErr == nil {
		t.Fatal("retry unexpectedly succeeded against an unreachable SSH address")
	}
	if errors.Is(secondErr, ErrAlreadyPrepared) {
		t.Fatalf("retry returned the duplicate-Prepare error: %v", secondErr)
	}
	if !errors.Is(secondErr, ssh.ErrSSHConnect) {
		t.Fatalf("retry error = %v, want a fresh SSH unreachable/dial error", secondErr)
	}
}

func TestPrepareAfterCloseCanPrepareAgain(t *testing.T) {
	originalDial, originalRemoteRun, originalOpenTunnel := dialSSHRemote, remoteRun, openTunnel
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel = originalDial, originalRemoteRun, originalOpenTunnel
	})
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return &gossh.Client{Conn: &fakeSSHConn{}}, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}
	var peers []net.Conn
	t.Cleanup(func() {
		for _, peer := range peers {
			_ = peer.Close()
		}
	})
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		peers = append(peers, peer)
		return yamux.Client(tunnel, nil)
	}

	e := New()
	t.Cleanup(e.Close)
	if err := e.Prepare(context.Background(), Config{}, nil); err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	e.Close()
	if err := e.Prepare(context.Background(), Config{}, nil); err != nil {
		t.Fatalf("Prepare after Close: %v", err)
	}
}

// closeTrackingSSHConn proves when an acquired SSH client is actually closed.
type closeTrackingSSHConn struct {
	fakeSSHConn
	closed     chan struct{}
	closeOnce  sync.Once
	closeCalls atomic.Int32
}

func newCloseTrackingSSHClient() (*gossh.Client, *closeTrackingSSHConn) {
	conn := &closeTrackingSSHConn{closed: make(chan struct{})}
	return &gossh.Client{Conn: conn}, conn
}

func (c *closeTrackingSSHConn) Close() error {
	c.closeCalls.Add(1)
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func TestPrepareTransportRemoteRunFailureClosesSSH(t *testing.T) {
	oldDial, oldRemoteRun := dialSSHRemote, remoteRun
	t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
	client, conn := newCloseTrackingSSHClient()
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return nil, nil, errors.New("remote command failed")
	}
	_, err := prepareTransport(context.Background(), Config{}, nil)
	if err == nil || !strings.Contains(err.Error(), "read remote resolv.conf") {
		t.Fatalf("prepareTransport error = %v", err)
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("acquired SSH client was not closed")
	}
}

func TestPrepareTransportLaterFailuresCloseSSH(t *testing.T) {
	tests := []struct {
		name       string
		cfg        Config
		openTunnel func(*gossh.Client, string) (*yamux.Session, error)
	}{
		{
			name: "router failure",
			cfg:  Config{Mode: "pac", PAC: filepath.Join(t.TempDir(), "missing.pac")},
		},
		{
			name: "openTunnel failure",
			openTunnel: func(*gossh.Client, string) (*yamux.Session, error) {
				return nil, errors.New("open tunnel failed")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldDial, oldRemoteRun, oldOpenTunnel := dialSSHRemote, remoteRun, openTunnel
			t.Cleanup(func() { dialSSHRemote, remoteRun, openTunnel = oldDial, oldRemoteRun, oldOpenTunnel })
			client, conn := newCloseTrackingSSHClient()
			dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
				return client, nil
			}
			remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
				return []byte("nameserver 1.1.1.1\n"), nil, nil
			}
			if tc.openTunnel != nil {
				openTunnel = tc.openTunnel
			}
			_, err := prepareTransport(context.Background(), tc.cfg, nil)
			if err == nil {
				t.Fatal("prepareTransport unexpectedly succeeded")
			}
			select {
			case <-conn.closed:
			default:
				t.Fatal("acquired SSH client was not closed")
			}
		})
	}
}

func TestTransportCloseConcurrentCallers(t *testing.T) {
	client, conn := newCloseTrackingSSHClient()
	transport := &transportActor{sshClient: client}
	results := make(chan error, 8)
	for range 8 {
		go func() { results <- transport.Close() }()
	}
	for range 8 {
		if err := <-results; err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("SSH client was not closed")
	}
	if got := conn.closeCalls.Load(); got != 1 {
		t.Fatalf("SSH Close calls = %d, want 1", got)
	}
}

func TestPrepareFailureAfterDialClosesSSHClient(t *testing.T) {
	originalDial, originalRemoteRun := dialSSHRemote, remoteRun
	t.Cleanup(func() {
		dialSSHRemote, remoteRun = originalDial, originalRemoteRun
	})
	client, conn := newCloseTrackingSSHClient()
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return nil, nil, errors.New("remote command failed")
	}

	err := New().Prepare(context.Background(), Config{}, nil)
	if err == nil || !strings.Contains(err.Error(), "read remote resolv.conf") {
		t.Fatalf("Prepare error = %v, want post-dial remote-command failure", err)
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("Prepare acquired an SSH client but did not close it after the later failure")
	}
}

func TestPrepareDoesNotCommitAfterConcurrentClose(t *testing.T) {
	originalDial, originalRemoteRun, originalOpenTunnel := dialSSHRemote, remoteRun, openTunnel
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel = originalDial, originalRemoteRun, originalOpenTunnel
	})
	client, conn := newCloseTrackingSSHClient()
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}

	tunnelConn, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	tunnelReady := make(chan struct{})
	releaseTunnel := make(chan struct{})
	var session *yamux.Session
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		close(tunnelReady)
		<-releaseTunnel
		var err error
		session, err = yamux.Client(tunnelConn, nil)
		return session, err
	}

	e := New()
	t.Cleanup(e.Close)
	prepareDone := make(chan error, 1)
	go func() { prepareDone <- e.Prepare(context.Background(), Config{}, nil) }()
	<-tunnelReady
	// Close completes while the acquired client and tunnel exist only in
	// Prepare's local variables. Prepare must not publish them afterwards.
	e.Close()
	close(releaseTunnel)
	err := <-prepareDone
	if err == nil {
		t.Fatal("Prepare succeeded after Close had already returned")
	}
	if !strings.Contains(err.Error(), "closed during prepare") {
		t.Fatalf("Prepare error = %v, want close-during-prepare rejection", err)
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("Prepare did not close its local SSH client after concurrent Close")
	}
	select {
	case <-session.CloseChan():
	default:
		t.Fatal("Prepare did not close its local tunnel after concurrent Close")
	}
	if e.prepared || e.session != nil || e.sshClient != nil {
		t.Fatal("Prepare committed resources after Close returned")
	}
}

func TestStartRejectsBeforePrepare(t *testing.T) {
	e := New()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if err := e.Start(a); err == nil {
		t.Fatal("Start before Prepare must fail")
	}
}

func TestStartRejectsNilConn(t *testing.T) {
	e := New()
	if err := e.Start(nil); err == nil || err.Error() != "nil tun conn" {
		t.Fatalf("Start(nil) error = %v, want nil tun conn", err)
	}
}

func TestRunThroughDoneChannelTerminates(t *testing.T) {
	// full Prepare path needs a live SSH server: covered by the e2e suite;
	// here we assert the Done() contract once started — via the e2e-tagged
	// test below on CI/local docker.
	t.Skip("see TestEngineE2E in engine_e2e_test.go (build tag e2e)")
}

// TestEngineDirectDialReturnsNativeUDPConn pins the engine's direct (PAC
// DIRECT) dialer to a real *net.UDPConn for "udp" dials: the UDP direct path
// relies on native datagram semantics — a wrapped conn would silently get
// the tunnel's length-prefix stream framing (see netstack.DirectDialer).
func TestEngineDirectDialReturnsNativeUDPConn(t *testing.T) {
	// no protector (CLI): the engine must keep the forwarders' default
	// direct dialing, i.e. hand out a nil DirectDialer
	if dd := protectedDirectDialer(nil); dd != nil {
		t.Fatal("nil protector must yield a nil DirectDialer (CLI default dialing)")
	}

	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	dd := protectedDirectDialer(&nopProtector{})
	conn, err := dd(context.Background(), "udp", target.LocalAddr().String())
	if err != nil {
		t.Fatalf("direct udp dial: %v", err)
	}
	defer conn.Close()
	if _, ok := conn.(*net.UDPConn); !ok {
		t.Fatalf("engine directDial must return *net.UDPConn for udp, got %T", conn)
	}
	// and TCP dials stay real TCP conns
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, _ := ln.Accept()
		if c != nil {
			c.Close()
		}
	}()
	tcp, err := dd(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("direct tcp dial: %v", err)
	}
	defer tcp.Close()
	if _, ok := tcp.(*net.TCPConn); !ok {
		t.Fatalf("engine directDial must return *net.TCPConn for tcp, got %T", tcp)
	}
}

type nopProtector struct{}

func (nopProtector) Protect(int) error { return nil }

// deadConn simulates the TUN side dying under the engine (e.g. Android
// revoking the VpnService fd): Read blocks until Close and then fails;
// Write always fails.
type deadConn struct {
	mu     sync.Mutex
	closed chan struct{}
}

func newDeadConn() *deadConn { return &deadConn{closed: make(chan struct{})} }
func (c *deadConn) Read(b []byte) (int, error) {
	<-c.closed
	return 0, errors.New("tun device closed")
}
func (c *deadConn) Write(b []byte) (int, error) { return 0, errors.New("tun device closed") }
func (c *deadConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}
func (c *deadConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (c *deadConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (c *deadConn) SetDeadline(time.Time) error      { return nil }
func (c *deadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *deadConn) SetWriteDeadline(time.Time) error { return nil }

// fakeSSHConn lets a white-box test own an *gossh.Client without an SSH
// server: run() only calls Close on it during teardown.
type fakeSSHConn struct {
	closeOnce sync.Once
}

func (c *fakeSSHConn) User() string          { return "test" }
func (c *fakeSSHConn) SessionID() []byte     { return nil }
func (c *fakeSSHConn) ClientVersion() []byte { return nil }
func (c *fakeSSHConn) ServerVersion() []byte { return nil }
func (c *fakeSSHConn) RemoteAddr() net.Addr  { return &net.TCPAddr{} }
func (c *fakeSSHConn) LocalAddr() net.Addr   { return &net.TCPAddr{} }
func (c *fakeSSHConn) SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error) {
	return false, nil, nil
}
func (c *fakeSSHConn) OpenChannel(name string, data []byte) (gossh.Channel, <-chan *gossh.Request, error) {
	return nil, nil, errors.New("no channels")
}
func (c *fakeSSHConn) Close() error {
	c.closeOnce.Do(func() {})
	return nil
}
func (c *fakeSSHConn) Wait() error { return nil }

// newTestEngine builds a Started engine without a real SSH server: a live
// yamux session over net.Pipe stands in for the tunnel (it stays open until
// run() tears it down) and a fake ssh client stands in for the SSH
// connection. tunConn plays the TUN link — pass a deadConn and close it to
// simulate the VpnService fd being revoked.
func newTestEngine(t *testing.T, tunConn net.Conn, mtu int) *Engine {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = b.Close() })
	session, err := yamux.Client(a, nil)
	if err != nil {
		t.Fatalf("yamux session: %v", err)
	}
	e := New()
	e.cfg = Config{MTU: mtu}
	e.session = session
	e.sshClient = &gossh.Client{Conn: &fakeSSHConn{}}
	if err := e.Start(tunConn); err != nil {
		t.Fatalf("start: %v", err)
	}
	return e
}

// TestEngineDoneFiresOnTunLinkDeath is the I1 regression: when the TUN side
// dies while the tunnel session is still open, Done must deliver "link
// closed". Pre-fix, run() blocked on session.CloseChan() forever and the app
// stayed "connected" over a dead data path.
func TestEngineDoneFiresOnTunLinkDeath(t *testing.T) {
	conn := newDeadConn()
	e := newTestEngine(t, conn, 1500)
	// The tunnel session must still be alive when the link dies.
	select {
	case <-e.session.CloseChan():
		t.Fatal("session must be open before the link dies")
	default:
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close tun conn: %v", err)
	}
	select {
	case err := <-e.Done():
		if err == nil || err.Error() != "link closed" {
			t.Fatalf("Done must report link closed, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not fire after the TUN link died")
	}
}

// TestEngineStopStillReportsCanceledWhenLinkDies guards the Stop path of the
// same select: the pumps exit on run-context cancellation too, so linkDead
// also fires on Stop — the result must stay context.Canceled, never
// "link closed".
func TestEngineStopStillReportsCanceledWhenLinkDies(t *testing.T) {
	// deadConn's Read never unblocks and nothing writes, so the link
	// cannot die on its own here — only Stop can end the run.
	conn := newDeadConn()
	e := newTestEngine(t, conn, 1500)
	e.Stop()
	select {
	case err := <-e.Done():
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stop must yield context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not fire after Stop")
	}
}

// TestEngineMTUReachesLinkEndpoint pins the M4 plumbing end-to-end inside
// the engine: Config.MTU (not a hard-coded constant) is what the gVisor
// stack sees as the link MTU. The CLI passes config.DefaultMTU (1451) — the
// value the endpoint used to return unconditionally — while mobile can pass
// the VpnService MTU (e.g. 1280) so gVisor never emits frames the kernel
// drops silently.
func TestEngineMTUReachesLinkEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		mtu  int
		want uint32
	}{
		{"non-default", 1280, 1280},
		{"cli value", config.DefaultMTU, uint32(config.DefaultMTU)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine(t, newDeadConn(), tc.mtu)
			t.Cleanup(func() {
				e.Stop()
				<-e.Done()
			})
			// Assert while the run is live: run() closes the stack on exit.
			info, ok := e.stack.NICInfo()[1]
			if !ok {
				t.Fatal("NIC 1 missing from stack")
			}
			if info.MTU != tc.want {
				t.Fatalf("gVisor link MTU = %d, want %d", info.MTU, tc.want)
			}
		})
	}
}

func TestEngineMTUZeroDefaultsTo1500(t *testing.T) {
	e := newTestEngine(t, newDeadConn(), 0)
	t.Cleanup(func() {
		e.Stop()
		<-e.Done()
	})
	info, ok := e.stack.NICInfo()[1]
	if !ok {
		t.Fatal("NIC 1 missing from stack")
	}
	if info.MTU != 1500 {
		t.Fatalf("gVisor link MTU = %d, want default 1500", info.MTU)
	}
}

// TestNewRouterModes verifies the single construction point for routers:
// default/global tunnels everything, pac consults the PAC file, and a bad
// PAC path fails (Prepare surfaces the error before any TUN work).
func TestNewRouterModes(t *testing.T) {
	r, err := NewRouter(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if direct, err := r.Route(context.Background(), "1.2.3.4:80"); direct || err != nil {
		t.Fatalf("global router must tunnel, got direct=%v err=%v", direct, err)
	}
	if direct, err := r.Route(context.Background(), "example.com:443"); direct || err != nil {
		t.Fatalf("global router must tunnel, got direct=%v err=%v", direct, err)
	}

	pac := filepath.Join(t.TempDir(), "proxy.pac")
	pacContent := `function FindProxyForURL(url, host) {
  if (shExpMatch(host, "*.internal.example.com")) return "DIRECT";
  return "PROXY proxy.example.com:8080";
}`
	if err := os.WriteFile(pac, []byte(pacContent), 0o644); err != nil {
		t.Fatal(err)
	}
	pr, err := NewRouter(context.Background(), "pac", pac)
	if err != nil {
		t.Fatal(err)
	}
	if direct, err := pr.Route(context.Background(), "gitlab.internal.example.com:80"); !direct || err != nil {
		t.Fatalf("PAC DIRECT must dial direct, got direct=%v err=%v", direct, err)
	}
	if direct, err := pr.Route(context.Background(), "www.google.com:80"); direct || err != nil {
		t.Fatalf("PAC PROXY must tunnel, got direct=%v err=%v", direct, err)
	}

	if _, err := NewRouter(context.Background(), "pac", filepath.Join(t.TempDir(), "missing.pac")); err == nil {
		t.Fatal("missing PAC must fail")
	}
}

func TestRemoteIPv6Probe(t *testing.T) {
	originalDial, originalRemoteRun, originalOpenTunnel := dialSSHRemote, remoteRun, openTunnel
	originalProbe := probeV6
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel = originalDial, originalRemoteRun, originalOpenTunnel
		probeV6 = originalProbe
	})
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return &gossh.Client{Conn: &fakeSSHConn{}}, nil
	}
	var peers []net.Conn
	t.Cleanup(func() {
		for _, peer := range peers {
			_ = peer.Close()
		}
	})
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		peers = append(peers, peer)
		return yamux.Client(tunnel, nil)
	}

	for _, tc := range []struct {
		name       string
		probeReply string
		want       bool
	}{
		{"server with working IPv6", "yes\n", true},
		{"IPv4-only VPS", "no\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probeV6 = func(context.Context, *gossh.Client) bool { return tc.probeReply == "yes\n" }
			remoteRun = func(_ context.Context, _ *gossh.Client, cmd string, _ map[string]string) ([]byte, []byte, error) {
				return []byte("nameserver 1.1.1.1\n"), nil, nil
			}
			e := New()
			t.Cleanup(e.Close)
			if err := e.Prepare(context.Background(), Config{}, nil); err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := e.RemoteIPv6(); got != tc.want {
				t.Errorf("RemoteIPv6 = %v, want %v", got, tc.want)
			}
		})
	}
}
