package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/ssh"
)

func TestPrepareFailureReturnsAfterTerminalDone(t *testing.T) {
	oldDial := dialSSHRemote
	t.Cleanup(func() { dialSSHRemote = oldDial })
	dialErr := errors.New("terminal prepare failure")
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return nil, dialErr
	}

	e := New()
	releaseWorker := make(chan struct{})
	workerExited := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWorker) }) }
	defer release()
	if !e.actor.Go("test-terminal-barrier", func(ctx context.Context) {
		<-ctx.Done()
		<-releaseWorker
		close(workerExited)
	}) {
		t.Fatal("could not install terminal barrier")
	}

	prepared := make(chan error, 1)
	go func() {
		_, err := e.Prepare(context.Background(), Config{}, nil)
		prepared <- err
	}()
	select {
	case err := <-prepared:
		t.Fatalf("Prepare returned before terminal teardown: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case err := <-prepared:
		if !errors.Is(err, dialErr) {
			t.Fatalf("Prepare error = %v, want dial failure", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Prepare did not return after terminal teardown was released")
	}
	select {
	case <-e.Done():
	default:
		t.Fatal("failed Prepare returned before Done")
	}
	select {
	case <-workerExited:
	default:
		t.Fatal("failed Prepare returned before owned workers exited")
	}
	if err := e.Wait(); !errors.Is(err, dialErr) {
		t.Fatalf("Wait = %v, want stable Prepare failure", err)
	}

	duplicate := make(chan error, 1)
	go func() {
		_, err := e.Prepare(context.Background(), Config{}, nil)
		duplicate <- err
	}()
	select {
	case err := <-duplicate:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("duplicate Prepare after failure = %v, want net.ErrClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("duplicate Prepare after failure did not return net.ErrClosed promptly")
	}
}

func TestDuplicatePrepareDoesNotWaitForOriginal(t *testing.T) {
	installSuccessfulPrepare(t)
	oldDial := dialSSHRemote
	t.Cleanup(func() { dialSSHRemote = oldDial })
	started := make(chan struct{})
	release := make(chan struct{})
	client, _ := newCloseTrackingSSHClient()
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		close(started)
		<-release
		return client, nil
	}
	e := New()
	t.Cleanup(func() { _ = e.Close() })
	first := make(chan error, 1)
	go func() {
		_, err := e.Prepare(context.Background(), Config{}, nil)
		first <- err
	}()
	<-started
	second := make(chan error, 1)
	go func() {
		_, err := e.Prepare(context.Background(), Config{}, nil)
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, ErrAlreadyPrepared) {
			t.Fatalf("duplicate Prepare = %v, want ErrAlreadyPrepared", err)
		}
	case <-time.After(time.Second):
		t.Fatal("duplicate Prepare waited for the original session")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("original Prepare: %v", err)
	}
}

type blockingFirstCloseSSHConn struct {
	fakeSSHConn
	started  chan struct{}
	release  chan struct{}
	returned chan struct{}
	calls    atomic.Int32
}

func (c *blockingFirstCloseSSHConn) Close() error {
	if c.calls.Add(1) == 1 {
		close(c.started)
		<-c.release
		close(c.returned)
	}
	return nil
}

func TestPrepareTransportJoinsRunningCancellationClose(t *testing.T) {
	oldDial, oldRemoteRun := dialSSHRemote, remoteRun
	t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
	conn := &blockingFirstCloseSSHConn{started: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(conn.release) }) }
	defer release()
	client := &gossh.Client{Conn: conn}
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return client, nil
	}
	remoteRun = func(ctx context.Context, _ *gossh.Client, _ string, _ map[string]string) ([]byte, []byte, error) {
		<-ctx.Done()
		<-conn.started
		return nil, nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	prepared := make(chan error, 1)
	go func() {
		_, err := prepareTransport(ctx, Config{}, nil)
		prepared <- err
	}()
	cancel()
	<-conn.started
	select {
	case err := <-prepared:
		t.Fatalf("prepareTransport returned before its SSH-close callback: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case err := <-prepared:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prepareTransport error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("prepareTransport did not return after the close callback finished")
	}
	select {
	case <-conn.returned:
	default:
		t.Fatal("prepareTransport returned before the close callback returned")
	}
}

func TestProbeRemoteIPv6JoinsCanceledProbe(t *testing.T) {
	oldDial := ipv6Dial
	t.Cleanup(func() { ipv6Dial = oldDial })
	blockedStarted := make(chan struct{})
	blockedExited := make(chan struct{})
	ipv6Dial = func(ctx context.Context, _ *gossh.Client, _, target string) (net.Conn, error) {
		if target == v6ProbeTargets[1] {
			close(blockedStarted)
			<-ctx.Done()
			close(blockedExited)
			return nil, ctx.Err()
		}
		<-blockedStarted
		left, right := net.Pipe()
		t.Cleanup(func() { _ = right.Close() })
		return left, nil
	}
	connected, err := probeRemoteIPv6(context.Background(), &gossh.Client{})
	if err != nil {
		t.Fatalf("probeRemoteIPv6 error = %v, want successful probe", err)
	}
	if !connected {
		t.Fatal("probeRemoteIPv6 = false, want first successful probe to win")
	}
	select {
	case <-blockedExited:
	default:
		t.Fatal("probeRemoteIPv6 returned before the canceled probe exited")
	}
}

func TestProbeRemoteIPv6RecoversProbePanic(t *testing.T) {
	oldDial := ipv6Dial
	t.Cleanup(func() { ipv6Dial = oldDial })
	ipv6Dial = func(_ context.Context, _ *gossh.Client, _, target string) (net.Conn, error) {
		if target == v6ProbeTargets[0] {
			panic("ipv6 probe boom")
		}
		return nil, errors.New("no ipv6")
	}
	connected, err := probeRemoteIPv6(context.Background(), &gossh.Client{})
	if connected {
		t.Fatal("probeRemoteIPv6 connected = true after one panic and one failure")
	}
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) {
		t.Fatalf("probeRemoteIPv6 error = %v, want lifecycle.PanicError", err)
	}
	if panicErr.Value != "ipv6 probe boom" {
		t.Fatalf("panic value = %v, want original probe panic", panicErr.Value)
	}
	if len(panicErr.Stack) == 0 || !strings.Contains(string(panicErr.Stack), "probeRemoteIPv6") {
		t.Fatalf("panic stack does not retain the probe frame: %s", panicErr.Stack)
	}
}

func TestEngineIPv6ProbePanicDoesNotFallbackToIPv4(t *testing.T) {
	installSuccessfulPrepare(t)
	oldDial := ipv6Dial
	oldOpenTunnel := openTunnel
	t.Cleanup(func() { ipv6Dial, openTunnel = oldDial, oldOpenTunnel })
	ipv6Dial = func(_ context.Context, _ *gossh.Client, _, target string) (net.Conn, error) {
		if target == v6ProbeTargets[0] {
			panic("engine ipv6 probe boom")
		}
		return nil, errors.New("no ipv6 route")
	}
	var tunnelCalls atomic.Int32
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnelCalls.Add(1)
		return nil, errors.New("fallback tunnel must not be attempted")
	}

	e := New()
	info, err := e.Prepare(context.Background(), Config{}, nil)
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) || !strings.Contains(err.Error(), "engine ipv6 probe boom") {
		t.Fatalf("Prepare = %v, want terminal IPv6 probe panic", err)
	}
	if info.RemoteIPv6 || len(info.DNSServers) != 0 {
		t.Fatalf("Prepare returned IPv4-fallback info after probe panic: %+v", info)
	}
	if got := tunnelCalls.Load(); got != 0 {
		t.Fatalf("Prepare continued to fallback tunnel %d time(s) after probe panic", got)
	}
	select {
	case <-e.Done():
	default:
		t.Fatal("probe panic returned before Engine terminal Done")
	}
	if waitErr := e.Wait(); !errors.As(waitErr, &panicErr) || !strings.Contains(waitErr.Error(), "engine ipv6 probe boom") {
		t.Fatalf("Wait = %v, want stable terminal probe panic", waitErr)
	}
}

func TestEngineChildDeathPrefersAdministrativeClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state := engineState{phase: "Running"}
	if err := state.shutdownLink(ctx); err != nil {
		t.Fatalf("coincident link death and Close = %v, want nil", err)
	}
}

type closeErrorSSHConn struct {
	fakeSSHConn
	closed chan struct{}
	err    error
	once   sync.Once
}

func (c *closeErrorSSHConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.err
}

func newStateTestEngine(state *engineState) *Engine {
	e := &Engine{}
	e.actor = lifecycle.Start(context.Background(), "engine-state-test", func(ctx context.Context, _ *lifecycle.Actor) error {
		<-ctx.Done()
		return state.shutdown(nil)
	})
	return e
}

func TestCloseJoinsPrepareHandoffTransportError(t *testing.T) {
	closeErr := errors.New("prepare handoff transport close")
	conn := &closeErrorSSHConn{closed: make(chan struct{}), err: closeErr}
	outcomes := make(chan prepareOutcome, 1)
	done := make(chan struct{})
	outcomes <- prepareOutcome{prepared: preparedTransport{transport: &transportActor{
		sshClient: &gossh.Client{Conn: conn},
	}}}
	go func() {
		<-conn.closed
		close(done)
	}()
	state := engineState{prepareOutcomes: outcomes, prepareDone: done}
	e := newStateTestEngine(&state)
	closed := make(chan error, 1)
	go func() { closed <- e.Close() }()
	select {
	case err := <-closed:
		if !errors.Is(err, closeErr) {
			t.Fatalf("Close = %v, want transport close error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close waited for Prepare before closing its transport unblocker")
	}
	if err := e.Wait(); !errors.Is(err, closeErr) {
		t.Fatalf("Wait = %v, want transport close error", err)
	}
}

func TestCloseJoinsStartHandoffFlowError(t *testing.T) {
	closeErr := errors.New("start handoff flow close")
	oldCloseFlows := closeDataPlaneFlows
	t.Cleanup(func() { closeDataPlaneFlows = oldCloseFlows })
	closeDataPlaneFlows = func(*dataPlane) error { return closeErr }
	tunConn := newDeadConn()
	outcomes := make(chan startOutcome, 1)
	done := make(chan struct{})
	outcomes <- startOutcome{dataPlane: &dataPlane{runtime: &stackRuntime{}}}
	go func() {
		<-tunConn.closed
		close(done)
	}()
	state := engineState{
		runtime:       Runtime{TUN: tunConn},
		startOutcomes: outcomes,
		startDone:     done,
	}
	e := newStateTestEngine(&state)
	closed := make(chan error, 1)
	go func() { closed <- e.Close() }()
	select {
	case err := <-closed:
		if !errors.Is(err, closeErr) {
			t.Fatalf("Close = %v, want flow close error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close waited for Start before closing the TUN unblocker")
	}
	if err := e.Wait(); !errors.Is(err, closeErr) {
		t.Fatalf("Wait = %v, want flow close error", err)
	}
}

func TestPrepareHandoffFailureIsStableTerminalResult(t *testing.T) {
	oldDial := dialSSHRemote
	t.Cleanup(func() { dialSSHRemote = oldDial })
	prepareErr := errors.New("stable prepare result")
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return nil, prepareErr
	}
	e := New()
	_, err := e.Prepare(context.Background(), Config{}, nil)
	if !errors.Is(err, prepareErr) {
		t.Fatalf("Prepare = %v", err)
	}
	if waitErr := e.Wait(); !errors.Is(waitErr, prepareErr) || strings.TrimSpace(err.Error()) != strings.TrimSpace(waitErr.Error()) {
		t.Fatalf("Prepare error %v and Wait error %v are not the stable terminal result", err, waitErr)
	}
}

type panicRouter struct{}

func (panicRouter) Route(context.Context, string) (bool, error) { panic("engine flow boom") }

func TestEngineFlowWorkerPanicTerminatesSession(t *testing.T) {
	oldNewRouter := newRouter
	t.Cleanup(func() { newRouter = oldNewRouter })
	newRouter = func(context.Context, string, string) (netstack.Router, error) {
		return panicRouter{}, nil
	}
	tunConn, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	e := prepareTestEngine(t, Config{})
	if err := e.Start(Runtime{TUN: tunConn}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := peer.Write(testUDPPacket()); err != nil {
		t.Fatalf("inject UDP packet: %v", err)
	}
	select {
	case <-e.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("flow worker panic did not terminate the Engine session")
	}
	var panicErr *lifecycle.PanicError
	if err := e.Wait(); !errors.As(err, &panicErr) || !strings.Contains(err.Error(), "engine flow boom") {
		t.Fatalf("Wait = %v, want supervised flow panic", err)
	}
}
