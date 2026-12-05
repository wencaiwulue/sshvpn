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
	"go.uber.org/goleak"
	gossh "golang.org/x/crypto/ssh"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/internal/lifecycle"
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
			_, err := e.Prepare(ctx, c.cfg, nil)
			if err == nil {
				t.Fatalf("%s: expected error", c.name)
			}
		})
	}
}

func TestPrepareFailureIsTerminal(t *testing.T) {
	oldDial := dialSSHRemote
	t.Cleanup(func() { dialSSHRemote = oldDial })
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return nil, ssh.ErrSSHConnect
	}

	e := New()
	_, firstErr := e.Prepare(context.Background(), Config{}, nil)
	if !errors.Is(firstErr, ssh.ErrSSHConnect) {
		t.Fatalf("first Prepare error = %v, want SSH connect error", firstErr)
	}
	_, secondErr := e.Prepare(context.Background(), Config{}, nil)
	if !errors.Is(secondErr, net.ErrClosed) {
		t.Fatalf("second Prepare error = %v, want net.ErrClosed", secondErr)
	}
}

func TestPrepareAfterCloseReturnsClosed(t *testing.T) {
	e := New()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Prepare(context.Background(), Config{}, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Prepare after Close = %v, want net.ErrClosed", err)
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

	_, err := New().Prepare(context.Background(), Config{}, nil)
	if err == nil || !strings.Contains(err.Error(), "read remote resolv.conf") {
		t.Fatalf("Prepare error = %v, want post-dial remote-command failure", err)
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("Prepare acquired an SSH client but did not close it after the later failure")
	}
}

func TestCloseDuringPrepareWaitsForWorker(t *testing.T) {
	defer goleak.VerifyNone(t)
	client, conn := newCloseTrackingSSHClient()
	oldDial, oldRemoteRun := dialSSHRemote, remoteRun
	t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	started := make(chan struct{})
	remoteRun = func(ctx context.Context, _ *gossh.Client, _ string, _ map[string]string) ([]byte, []byte, error) {
		close(started)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	e := New()
	prepared := make(chan error, 1)
	go func() {
		_, err := e.Prepare(context.Background(), Config{}, nil)
		prepared <- err
	}()
	<-started
	closed := make(chan error, 1)
	go func() { closed <- e.Close() }()
	select {
	case err := <-closed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Close = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel Prepare")
	}
	if err := <-prepared; !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare = %v, want context.Canceled", err)
	}
	select {
	case <-conn.closed:
	default:
		t.Fatal("Close returned before the attempt SSH client closed")
	}
}

type recordingGuard struct {
	restores atomic.Int32
	err      error
}

func (g *recordingGuard) Restore() error {
	g.restores.Add(1)
	return g.err
}

func TestStartBeforePrepareConsumesRuntime(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := New()
	conn := newDeadConn()
	guard := &recordingGuard{}
	if err := e.Start(Runtime{TUN: conn, Network: guard}); err == nil {
		t.Fatal("Start before Prepare succeeded")
	}
	if !conn.isClosed() || guard.restores.Load() != 1 {
		t.Fatal("failed Start did not consume Runtime")
	}
	select {
	case <-e.Done():
	default:
		t.Fatal("failed Start did not reach terminal Done")
	}
}

func TestStartAfterCloseConsumesRuntime(t *testing.T) {
	defer goleak.VerifyNone(t)
	for range 64 {
		e := New()
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		conn := newDeadConn()
		guard := &recordingGuard{}
		if err := e.Start(Runtime{TUN: conn, Network: guard}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Start after Close = %v, want net.ErrClosed", err)
		}
		if !conn.isClosed() || guard.restores.Load() != 1 {
			t.Fatal("Start on a terminal engine did not consume Runtime")
		}
	}
}

func TestConcurrentCloseIsStable(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := New()
	results := make(chan error, 16)
	for range 16 {
		go func() { results <- e.Close() }()
	}
	for range 16 {
		if err := <-results; err != nil {
			t.Fatalf("Close new engine: %v", err)
		}
	}
	select {
	case <-e.Done():
	case <-time.After(time.Second):
		t.Fatal("Done did not close")
	}
}

func TestStartRejectsNilConn(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := prepareTestEngine(t, Config{})
	if err := e.Start(Runtime{}); err == nil || !strings.Contains(err.Error(), "nil tun conn") {
		t.Fatalf("Start(nil) error = %v, want nil tun conn", err)
	}
}

// TestEngineDirectDialReturnsNativeUDPConn pins the engine's direct (PAC
// DIRECT) dialer to a real *net.UDPConn for "udp" dials.
func TestEngineDirectDialReturnsNativeUDPConn(t *testing.T) {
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

// deadConn simulates the TUN side dying under the engine.
type deadConn struct {
	mu     sync.Mutex
	closed chan struct{}
}

func newDeadConn() *deadConn { return &deadConn{closed: make(chan struct{})} }
func (c *deadConn) Read([]byte) (int, error) {
	<-c.closed
	return 0, errors.New("tun device closed")
}
func (c *deadConn) Write([]byte) (int, error) { return 0, errors.New("tun device closed") }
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
func (c *deadConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}
func (c *deadConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (c *deadConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (c *deadConn) SetDeadline(time.Time) error      { return nil }
func (c *deadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *deadConn) SetWriteDeadline(time.Time) error { return nil }

// fakeSSHConn lets a white-box test own an *gossh.Client without an SSH server.
type fakeSSHConn struct {
	closeOnce sync.Once
}

func (c *fakeSSHConn) User() string          { return "test" }
func (c *fakeSSHConn) SessionID() []byte     { return nil }
func (c *fakeSSHConn) ClientVersion() []byte { return nil }
func (c *fakeSSHConn) ServerVersion() []byte { return nil }
func (c *fakeSSHConn) RemoteAddr() net.Addr  { return &net.TCPAddr{} }
func (c *fakeSSHConn) LocalAddr() net.Addr   { return &net.TCPAddr{} }
func (c *fakeSSHConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, nil
}
func (c *fakeSSHConn) OpenChannel(string, []byte) (gossh.Channel, <-chan *gossh.Request, error) {
	return nil, nil, errors.New("no channels")
}
func (c *fakeSSHConn) Close() error {
	c.closeOnce.Do(func() {})
	return nil
}
func (c *fakeSSHConn) Wait() error { return nil }

func installSuccessfulPrepare(t *testing.T) {
	t.Helper()
	oldDial, oldRemoteRun, oldOpenTunnel := dialSSHRemote, remoteRun, openTunnel
	t.Cleanup(func() { dialSSHRemote, remoteRun, openTunnel = oldDial, oldRemoteRun, oldOpenTunnel })
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return &gossh.Client{Conn: &fakeSSHConn{}}, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		return yamux.Client(tunnel, nil)
	}
}

func prepareTestEngine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	installSuccessfulPrepare(t)
	e := New()
	t.Cleanup(func() { _ = e.Close() })
	info, err := e.Prepare(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(info.DNSServers) == 0 {
		t.Fatal("Prepare returned no DNS servers")
	}
	return e
}

func newTestEngine(t *testing.T, runtime Runtime) *Engine {
	t.Helper()
	e := prepareTestEngine(t, Config{})
	if err := e.Start(runtime); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return e
}

func TestEnginePrepareDoesNotCancelTransport(t *testing.T) {
	defer goleak.VerifyNone(t)
	oldDial, oldRemoteRun, oldOpenTunnel, oldProbeV6 := dialSSHRemote, remoteRun, openTunnel, probeV6
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel, probeV6 = oldDial, oldRemoteRun, oldOpenTunnel, oldProbeV6
	})

	client, conn := newCloseTrackingSSHClient()
	dialSSHRemote = func(ctx context.Context, _ *ssh.SshConfig, _ <-chan struct{}) (*gossh.Client, error) {
		context.AfterFunc(ctx, func() { _ = client.Close() })
		return client, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}
	probeV6 = func(context.Context, *gossh.Client) (bool, error) { return false, nil }
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		session, err := yamux.Client(tunnel, nil)
		if err != nil {
			return nil, err
		}
		go func() {
			select {
			case <-conn.closed:
				_ = session.Close()
			case <-session.CloseChan():
			}
		}()
		return session, nil
	}

	e := New()
	defer func() { _ = e.Close() }()
	if _, err := e.Prepare(context.Background(), Config{}, nil); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// The real SSH watcher closes its connection when the Prepare worker's
	// context is canceled. Give that asynchronous callback a bounded window;
	// if it fires, wait for the dependent tunnel to terminate the Engine so the
	// broken implementation reaches Start deterministically.
	select {
	case <-conn.closed:
		select {
		case <-e.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("SSH closed after Prepare but Engine did not observe tunnel death")
		}
	case <-time.After(100 * time.Millisecond):
		select {
		case <-conn.closed:
			t.Fatal("SSH client closed after the Prepare worker returned")
		default:
		}
	}

	if err := e.Start(Runtime{TUN: newDeadConn()}); err != nil {
		t.Fatalf("Start after Prepare = %v, want success", err)
	}
	select {
	case <-conn.closed:
		t.Fatal("successful Start did not keep the SSH client open")
	default:
	}

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-conn.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("explicit Close did not close the SSH client")
	}
}

func TestEngineTunDeathPreservesCause(t *testing.T) {
	defer goleak.VerifyNone(t)
	conn := newDeadConn()
	e := newTestEngine(t, Runtime{TUN: conn})
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not fire after the TUN link died")
	}
	if err := e.Wait(); err == nil || !strings.Contains(err.Error(), "link closed") || errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v, want link closed without cancellation", err)
	}
}

func TestEngineExplicitCloseReturnsNil(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := newTestEngine(t, Runtime{TUN: newDeadConn()})
	if err := e.Close(); err != nil {
		t.Fatalf("Close = %v, want nil", err)
	}
	if err := e.Wait(); err != nil {
		t.Fatalf("Wait = %v, want nil", err)
	}
}

func TestEngineCloseJoinsRestoreFailure(t *testing.T) {
	defer goleak.VerifyNone(t)
	guard := &recordingGuard{err: errors.New("restore")}
	e := newTestEngine(t, Runtime{TUN: newDeadConn(), Network: guard})
	if err := e.Close(); !errors.Is(err, guard.err) {
		t.Fatalf("Close = %v, want restore error", err)
	}
	if !errors.Is(e.Wait(), guard.err) {
		t.Fatalf("Wait = %v, want restore error", e.Wait())
	}
	if got := guard.restores.Load(); got != 1 {
		t.Fatalf("Restore calls = %d, want 1", got)
	}
}

func TestRepeatedStartLeavesNewRuntimeWithCaller(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := newTestEngine(t, Runtime{TUN: newDeadConn()})
	conn := newDeadConn()
	guard := &recordingGuard{}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = guard.Restore()
	})
	if err := e.Start(Runtime{TUN: conn, Network: guard}); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("second Start = %v, want ErrAlreadyStarted", err)
	}
	if conn.isClosed() || guard.restores.Load() != 0 {
		t.Fatal("repeated Start consumed the caller's new Runtime")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if conn.isClosed() || guard.restores.Load() != 0 {
		t.Fatal("closing the first session consumed the rejected Runtime")
	}
}

type blockingProtector struct {
	ctx     context.Context
	started chan struct{}
	exited  chan struct{}
	once    sync.Once
}

func (p *blockingProtector) Protect(int) error {
	p.once.Do(func() { close(p.started) })
	<-p.ctx.Done()
	close(p.exited)
	return nil
}

func TestDoneWaitsForBlockedFlow(t *testing.T) {
	defer goleak.VerifyNone(t)
	installSuccessfulPrepare(t)
	pac := filepath.Join(t.TempDir(), "direct.pac")
	if err := os.WriteFile(pac, []byte(`function FindProxyForURL(url, host) { return "DIRECT"; }`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	protector := &blockingProtector{ctx: ctx, started: make(chan struct{}), exited: make(chan struct{})}
	e := New()
	if _, err := e.Prepare(ctx, Config{Mode: "pac", PAC: pac}, protector); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	tunConn, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	if err := e.Start(Runtime{TUN: tunConn}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := peer.Write(testUDPPacket()); err != nil {
		t.Fatalf("inject UDP packet: %v", err)
	}
	select {
	case <-protector.started:
	case <-time.After(5 * time.Second):
		t.Fatal("flow never reached the blocking direct dialer")
	}

	closed := make(chan error, 1)
	go func() { closed <- e.Close() }()
	select {
	case <-e.Done():
		t.Fatal("Done fired while the flow dialer was blocked")
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not join the blocked flow")
	}
	select {
	case <-protector.exited:
	default:
		t.Fatal("Done fired before the blocked dialer exited")
	}
}

func testUDPPacket() []byte {
	buf := make([]byte, header.IPv4MinimumSize+header.UDPMinimumSize)
	src := tcpip.AddrFromSlice(net.ParseIP("192.168.0.1").To4())
	dst := tcpip.AddrFromSlice(net.ParseIP("192.0.2.1").To4())
	ip := header.IPv4(buf)
	ip.Encode(&header.IPv4Fields{
		TTL: 64, Protocol: uint8(udp.ProtocolNumber), TotalLength: uint16(len(buf)), SrcAddr: src, DstAddr: dst,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	udpHeader := header.UDP(buf[header.IPv4MinimumSize:])
	udpHeader.Encode(&header.UDPFields{SrcPort: 54321, DstPort: 53, Length: header.UDPMinimumSize})
	checksum := header.PseudoHeaderChecksum(udp.ProtocolNumber, src, dst, header.UDPMinimumSize)
	udpHeader.SetChecksum(^udpHeader.CalculateChecksum(checksum))
	return buf
}

func TestCloseDuringStartWaitsForWorker(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := prepareTestEngine(t, Config{})
	oldNewStackRuntime := newStackRuntime
	t.Cleanup(func() { newStackRuntime = oldNewStackRuntime })
	startStarted := make(chan struct{})
	startExited := make(chan struct{})
	newStackRuntime = func(ctx context.Context, _ net.Conn, _ uint32) (*stackRuntime, error) {
		close(startStarted)
		<-ctx.Done()
		close(startExited)
		return &stackRuntime{}, ctx.Err()
	}
	conn := newDeadConn()
	guard := &recordingGuard{}
	started := make(chan error, 1)
	go func() { started <- e.Start(Runtime{TUN: conn, Network: guard}) }()
	<-startStarted
	if err := e.Close(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v, want context.Canceled", err)
	}
	select {
	case <-startExited:
	default:
		t.Fatal("Close returned before the Start worker exited")
	}
	if !conn.isClosed() {
		t.Fatal("Close returned before the TUN connection closed")
	}
	if got := guard.restores.Load(); got != 1 {
		t.Fatalf("Restore calls = %d, want 1", got)
	}
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("Start = %v, want context.Canceled", err)
	}
}

func TestEnginePreparePanicAfterSSHAcquisitionClosesClient(t *testing.T) {
	defer goleak.VerifyNone(t)
	client, conn := newCloseTrackingSSHClient()
	oldDial, oldRemoteRun := dialSSHRemote, remoteRun
	t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		panic("remote run boom")
	}

	e := New()
	_, _ = e.Prepare(context.Background(), Config{}, nil)
	select {
	case <-conn.closed:
	default:
		t.Fatal("Prepare panic returned before closing the acquired SSH client")
	}
	var panicErr *lifecycle.PanicError
	if !errors.As(e.Wait(), &panicErr) || !strings.Contains(e.Wait().Error(), "remote run boom") {
		t.Fatalf("Wait = %v, want original remoteRun panic", e.Wait())
	}
}

type trackingLinkEndpoint struct {
	stack.LinkEndpoint
	closed    chan struct{}
	waited    chan struct{}
	closeOnce sync.Once
	waitOnce  sync.Once
}

func (l *trackingLinkEndpoint) Close() {
	l.closeOnce.Do(func() { close(l.closed) })
	l.LinkEndpoint.Close()
}

func (l *trackingLinkEndpoint) Wait() {
	l.LinkEndpoint.Wait()
	if l.waited != nil {
		l.waitOnce.Do(func() { close(l.waited) })
	}
}

func TestEngineStartPanicAfterPartialDataPlaneClosesResources(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := prepareTestEngine(t, Config{})
	oldSetHandlers := setDataPlaneHandlers
	t.Cleanup(func() { setDataPlaneHandlers = oldSetHandlers })
	var partial *dataPlane
	linkClosed := make(chan struct{})
	setDataPlaneHandlers = func(plane *dataPlane) {
		plane.runtime.link = &trackingLinkEndpoint{LinkEndpoint: plane.runtime.link, closed: linkClosed}
		partial = plane
		panic("start boom")
	}
	conn := newDeadConn()
	guard := &recordingGuard{}
	err := e.Start(Runtime{TUN: conn, Network: guard})
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) || !strings.Contains(err.Error(), "start boom") {
		t.Fatalf("Start = %v, want original data-plane panic", err)
	}
	if partial == nil || partial.runtime == nil || partial.runtime.stack == nil || partial.flows == nil {
		t.Fatal("panic fixture did not construct a partial data plane")
	}
	if !conn.isClosed() || guard.restores.Load() != 1 {
		t.Fatal("Start panic did not consume Runtime")
	}
	select {
	case <-linkClosed:
	default:
		t.Fatal("Start returned before the partial TUN link closed")
	}
	select {
	case <-partial.flows.Done():
	default:
		t.Fatal("Start returned before the partial FlowSupervisor stopped")
	}
	select {
	case <-e.Done():
	default:
		t.Fatal("Start panic did not reach terminal Done")
	}
	if !errors.As(e.Wait(), &panicErr) || !strings.Contains(e.Wait().Error(), "start boom") {
		t.Fatalf("Wait = %v, want stable data-plane panic", e.Wait())
	}
}

func TestEngineStackConstructorPanicClosesPartialRuntime(t *testing.T) {
	defer goleak.VerifyNone(t)
	e := prepareTestEngine(t, Config{})
	oldNewGVisorStack, oldNewTunEndpoint := newGVisorStack, newTunEndpoint
	t.Cleanup(func() { newGVisorStack, newTunEndpoint = oldNewGVisorStack, oldNewTunEndpoint })
	linkClosed := make(chan struct{})
	linkWaited := make(chan struct{})
	newTunEndpoint = func(ctx context.Context, conn net.Conn, mtu uint32) (stack.LinkEndpoint, <-chan struct{}) {
		link, dead := oldNewTunEndpoint(ctx, conn, mtu)
		return &trackingLinkEndpoint{LinkEndpoint: link, closed: linkClosed, waited: linkWaited}, dead
	}
	newGVisorStack = func(stack.Options) *stack.Stack { panic("stack constructor boom") }

	conn := newDeadConn()
	guard := &recordingGuard{}
	err := e.Start(Runtime{TUN: conn, Network: guard})
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) || !strings.Contains(err.Error(), "stack constructor boom") {
		t.Fatalf("Start = %v, want original stack constructor panic", err)
	}
	select {
	case <-linkClosed:
	default:
		t.Fatal("Start returned before the constructor-local TUN link closed")
	}
	if !conn.isClosed() || guard.restores.Load() != 1 {
		t.Fatal("stack constructor panic did not consume Runtime")
	}
	select {
	case <-e.Done():
	default:
		t.Fatal("stack constructor panic did not reach terminal Done")
	}
	select {
	case <-linkWaited:
	default:
		t.Fatal("Done fired before the pre-Attach TUN actor was joined")
	}
	if !errors.As(e.Wait(), &panicErr) || !strings.Contains(e.Wait().Error(), "stack constructor boom") {
		t.Fatalf("Wait = %v, want stable stack constructor panic", e.Wait())
	}
}

func TestEnginePrepareWorkerPanic(t *testing.T) {
	defer goleak.VerifyNone(t)
	oldDial := dialSSHRemote
	t.Cleanup(func() { dialSSHRemote = oldDial })
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		panic("prepare boom")
	}
	e := New()
	_, _ = e.Prepare(context.Background(), Config{}, nil)
	var panicErr *lifecycle.PanicError
	if !errors.As(e.Wait(), &panicErr) {
		t.Fatalf("Wait = %v, want lifecycle.PanicError", e.Wait())
	}
	if !strings.Contains(e.Wait().Error(), "prepare boom") {
		t.Fatalf("Wait = %v, want prepare panic", e.Wait())
	}
}

func TestEngineMTUReachesLinkEndpoint(t *testing.T) {
	defer goleak.VerifyNone(t)
	for _, tc := range []struct {
		name string
		mtu  int
		want uint32
	}{
		{"non-default", 1280, 1280},
		{"cli value", config.DefaultMTU, uint32(config.DefaultMTU)},
		{"zero defaults", 0, 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mtu == 0 {
				tc.mtu = 1500
			}
			conn := newDeadConn()
			runtime, err := newStack(context.Background(), conn, uint32(tc.mtu))
			if err != nil {
				t.Fatal(err)
			}
			info, ok := runtime.stack.NICInfo()[1]
			if !ok {
				t.Fatal("NIC 1 missing from stack")
			}
			if info.MTU != tc.want {
				t.Fatalf("gVisor link MTU = %d, want %d", info.MTU, tc.want)
			}
			runtime.close()
			_ = conn.Close()
			runtime.wait()
		})
	}
}

// TestNewRouterModes verifies the single construction point for routers.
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
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"server with working IPv6", true},
		{"IPv4-only VPS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installSuccessfulPrepare(t)
			originalProbe := probeV6
			t.Cleanup(func() { probeV6 = originalProbe })
			probeV6 = func(context.Context, *gossh.Client) (bool, error) { return tc.want, nil }
			e := New()
			t.Cleanup(func() { _ = e.Close() })
			info, err := e.Prepare(context.Background(), Config{}, nil)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if info.RemoteIPv6 != tc.want {
				t.Errorf("RemoteIPv6 = %v, want %v", info.RemoteIPv6, tc.want)
			}
		})
	}
}
