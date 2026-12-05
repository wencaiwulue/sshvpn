package mobile

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"

	core "github.com/wencaiwulue/sship/pkg/engine"
)

func TestRingBuffer(t *testing.T) {
	for i := 0; i < ringSize+50; i++ {
		addLogToRing("line " + string(rune('a'+i%26)) + " " + itoa(i))
	}
	logs := GetLogs()
	lines := strings.Split(strings.TrimRight(logs, "\n"), "\n")
	if len(lines) != ringSize {
		t.Fatalf("ring must cap at %d entries, got %d", ringSize, len(lines))
	}
	if !strings.Contains(lines[len(lines)-1], itoa(ringSize+49)) {
		t.Fatalf("newest entry missing: %q", lines[len(lines)-1])
	}
}

func TestRingBufferMemoryBounded(t *testing.T) {
	for i := 0; i < 10_000; i++ {
		addLogToRing("bounded-memory probe")
	}
	if got := ringCapacity(); got != ringSize {
		t.Fatalf("ring backing storage capacity = %d, want fixed capacity %d after 10,000 writes", got, ringSize)
	}
}

func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}

func TestEngineStartRejectsBadFD(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	l := &noopListener{}
	if err := e.Start(-1, 1500, l); err == nil {
		t.Fatal("expected error for fd -1")
	}
}

// Engine.Start transfers a successfully wrapped fd to core exactly once,
// including when core startup fails. The mobile wrapper must not close it too.
func TestEngineStartFailureClosesConnExactlyOnce(t *testing.T) {
	original := newFileConn
	defer func() { newFileConn = original }()

	left, right := net.Pipe()
	defer right.Close()
	tracked := &closeCountingConn{Conn: left}
	newFileConn = func(fd, mtu int) (net.Conn, error) {
		if fd != 7 || mtu != 1500 {
			t.Fatalf("unexpected NewFileConn arguments: fd=%d mtu=%d", fd, mtu)
		}
		return tracked, nil
	}

	e := NewEngine() // deliberately not Prepared: engine.Start must fail
	if err := e.Start(7, 1500, noopListener{}); err == nil {
		t.Fatal("expected Start on an unprepared engine to fail")
	}
	if tracked.closes != 1 {
		t.Fatalf("conn closed %d times, want exactly once", tracked.closes)
	}
}

func TestEngineRepeatedStartClosesOnlyRejectedConn(t *testing.T) {
	original := newFileConn
	t.Cleanup(func() { newFileConn = original })
	left1, right1 := net.Pipe()
	left2, right2 := net.Pipe()
	t.Cleanup(func() { _ = right1.Close(); _ = right2.Close() })
	first := &closeCountingConn{Conn: left1}
	closeErr := errors.New("rejected conn close")
	second := &closeCountingConn{Conn: left2, closeErr: closeErr}
	calls := 0
	newFileConn = func(int, int) (net.Conn, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		return second, nil
	}
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(func() { _ = e.Stop() })

	if err := e.Start(7, 1500, nil); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	err := e.Start(8, 1500, nil)
	if !errors.Is(err, core.ErrAlreadyStarted) {
		t.Fatalf("second Start = %v, want ErrAlreadyStarted", err)
	}
	if !errors.Is(err, closeErr) {
		t.Fatalf("second Start = %v, want rejected conn close error", err)
	}
	if second.closes != 1 {
		t.Fatalf("rejected conn closed %d times, want exactly once", second.closes)
	}
	if first.closes != 0 {
		t.Fatal("repeated Start closed the live session's conn")
	}
	if err := e.Stop(); err != nil {
		t.Fatal(err)
	}
	if first.closes != 1 || second.closes != 1 {
		t.Fatalf("Close counts after Stop = first %d, second %d; want 1, 1", first.closes, second.closes)
	}
}

type recordingListener struct {
	mu           sync.Mutex
	events       []string
	disconnected chan struct{}
}

func (l *recordingListener) OnConnected() {
	l.mu.Lock()
	l.events = append(l.events, "connected")
	l.mu.Unlock()
}
func (l *recordingListener) OnDisconnected(string) {
	l.mu.Lock()
	l.events = append(l.events, "disconnected")
	l.mu.Unlock()
	close(l.disconnected)
}
func (l *recordingListener) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

func TestEngineEventsAreOrderedAndTerminal(t *testing.T) {
	oldNewFileConn := newFileConn
	t.Cleanup(func() { newFileConn = oldNewFileConn })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	newFileConn = func(int, int) (net.Conn, error) { return left, nil }
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	listener := &recordingListener{disconnected: make(chan struct{})}
	if err := e.Start(7, 1500, listener); err != nil {
		t.Fatal(err)
	}
	if got := listener.snapshot(); len(got) != 1 || got[0] != "connected" {
		t.Fatalf("events before Done = %v", got)
	}
	close(coreEngine.done)
	select {
	case <-listener.disconnected:
	case <-time.After(time.Second):
		t.Fatal("OnDisconnected did not follow Done")
	}
	got := listener.snapshot()
	if len(got) != 2 || got[0] != "connected" || got[1] != "disconnected" {
		t.Fatalf("event order = %v", got)
	}
}

func TestEngineStopWaitsForConcurrentStartEventRegistration(t *testing.T) {
	original := newFileConn
	t.Cleanup(func() { newFileConn = original })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	tracked := &closeCountingConn{Conn: left}
	newFileConn = func(int, int) (net.Conn, error) { return tracked, nil }
	coreEngine := &fakeCoreEngine{
		done:         make(chan struct{}),
		startStarted: make(chan struct{}),
		startRelease: make(chan struct{}),
		closeStarted: make(chan struct{}),
	}
	e := NewEngine()
	e.eng = coreEngine
	listener := &recordingListener{disconnected: make(chan struct{})}

	startResult := make(chan error, 1)
	go func() { startResult <- e.Start(7, 1500, listener) }()
	<-coreEngine.startStarted
	stopResult := make(chan error, 1)
	go func() { stopResult <- e.Stop() }()
	<-coreEngine.closeStarted

	var stopErr error
	stopFinished := false
	select {
	case stopErr = <-stopResult:
		stopFinished = true
		if stopErr != nil {
			t.Fatalf("Stop: %v", stopErr)
		}
		if tracked.closes != 1 {
			t.Fatalf("Stop returned with conn Close calls = %d, want 1", tracked.closes)
		}
	case <-time.After(30 * time.Millisecond):
	}
	close(coreEngine.startRelease)
	if err := <-startResult; err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !stopFinished {
		select {
		case stopErr = <-stopResult:
		case <-time.After(time.Second):
			t.Fatal("Stop did not finish core teardown")
		}
	}
	if stopErr != nil {
		t.Fatalf("Stop: %v", stopErr)
	}
	select {
	case <-listener.disconnected:
	case <-time.After(time.Second):
		t.Fatal("event actor did not publish OnDisconnected after core Done")
	}
	got := listener.snapshot()
	if len(got) != 2 || got[0] != "connected" || got[1] != "disconnected" {
		t.Fatalf("event order = %v, want connected then disconnected", got)
	}
	if tracked.closes != 1 {
		t.Fatalf("conn Close calls = %d, want 1", tracked.closes)
	}
}

type reentrantStopListener struct {
	engine             *Engine
	stopOnConnected    bool
	connectedStop      chan error
	disconnectedStop   chan error
	disconnectedCalled chan struct{}
	disconnectOnce     sync.Once
}

func (l *reentrantStopListener) OnConnected() {
	if l.stopOnConnected {
		l.connectedStop <- l.engine.Stop()
	}
}
func (l *reentrantStopListener) OnDisconnected(string) {
	l.disconnectOnce.Do(func() { close(l.disconnectedCalled) })
	l.disconnectedStop <- l.engine.Stop()
}

func TestEngineStopReentrantFromOnConnected(t *testing.T) {
	original := newFileConn
	t.Cleanup(func() { newFileConn = original })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	newFileConn = func(int, int) (net.Conn, error) { return left, nil }
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	listener := &reentrantStopListener{
		engine: e, stopOnConnected: true, connectedStop: make(chan error, 1),
		disconnectedStop: make(chan error, 1), disconnectedCalled: make(chan struct{}),
	}
	started := make(chan error, 1)
	go func() { started <- e.Start(7, 1500, listener) }()
	select {
	case err := <-listener.connectedStop:
		if err != nil {
			t.Fatalf("Stop in OnConnected: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop deadlocked inside OnConnected")
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Start did not finish after reentrant Stop")
	}
	select {
	case err := <-listener.disconnectedStop:
		if err != nil {
			t.Fatalf("Stop in OnDisconnected: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("OnDisconnected was not published after reentrant Stop")
	}
}

func TestEngineStopReentrantFromOnDisconnected(t *testing.T) {
	original := newFileConn
	t.Cleanup(func() { newFileConn = original })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	newFileConn = func(int, int) (net.Conn, error) { return left, nil }
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	listener := &reentrantStopListener{
		engine: e, disconnectedStop: make(chan error, 1), disconnectedCalled: make(chan struct{}),
	}
	if err := e.Start(7, 1500, listener); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- e.Stop() }()
	select {
	case <-listener.disconnectedCalled:
	case <-time.After(time.Second):
		t.Fatal("OnDisconnected was not called")
	}
	select {
	case err := <-listener.disconnectedStop:
		if err != nil {
			t.Fatalf("Stop in OnDisconnected: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop self-joined the event actor inside OnDisconnected")
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("outer Stop did not finish core teardown")
	}
}

func TestEngineStopWaitsForCoreClose(t *testing.T) {
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	coreEngine.closeStarted = make(chan struct{})
	coreEngine.closeRelease = make(chan struct{})
	stopped := make(chan error, 1)
	go func() { stopped <- e.Stop() }()
	<-coreEngine.closeStarted
	select {
	case <-stopped:
		t.Fatal("Stop returned before core Close")
	case <-time.After(30 * time.Millisecond):
	}
	close(coreEngine.closeRelease)
	if err := <-stopped; err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestEngineStopConcurrent(t *testing.T) {
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	results := make(chan error, 2)
	go func() { results <- e.Stop() }()
	go func() { results <- e.Stop() }()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
	if got := coreEngine.closeCalls.Load(); got != 1 {
		t.Fatalf("core Close calls = %d, want 1", got)
	}
}

type closeCountingConn struct {
	net.Conn
	closes   int
	closeErr error
}

func (c *closeCountingConn) Close() error {
	c.closes++
	return errors.Join(c.Conn.Close(), c.closeErr)
}

func TestAndroidDNSServers(t *testing.T) {
	tests := []struct {
		name    string
		servers []string
		want    string
		wantErr bool
	}{
		{name: "IPv4 loopback only", servers: []string{"127.0.0.53"}, wantErr: true},
		{name: "IPv6 loopback only", servers: []string{"::1"}, wantErr: true},
		{name: "entire IPv4 loopback range", servers: []string{"127.1.2.3"}, wantErr: true},
		{name: "mixed keeps upstream", servers: []string{"127.0.0.53", "8.8.8.8"}, want: "8.8.8.8"},
		{name: "empty after filtering", servers: []string{"127.0.0.1", "::1"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := androidDNSServers(tt.servers)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "configure a real upstream resolver on the server") {
					t.Fatalf("expected actionable loopback-only error, got dns=%q err=%v", got, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("androidDNSServers() = %q, %v; want %q, nil", got, err, tt.want)
			}
		})
	}
}

func TestPrepareNilConfig(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	if _, err := e.Prepare(nil, nil); err == nil {
		t.Fatal("expected error for nil config")
	}
}

func TestPrepareCapturesUnpinnedHostKeyForTOFU(t *testing.T) {
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(func() { _ = e.Stop() })
	if _, err := e.Prepare(&MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p"}, nil); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if coreEngine.config.SSH.HostKeyCallback == nil {
		t.Fatal("Prepare did not install the mobile host-key policy")
	}
	key := newMobileTestPublicKey(t)
	if err := coreEngine.config.SSH.HostKeyCallback.Callback("test.invalid:22", nil, key); err != nil {
		t.Fatalf("unpinned callback rejected first key: %v", err)
	}
	if got, want := e.HostKeyFingerprint(), gossh.FingerprintSHA256(key); got != want {
		t.Fatalf("HostKeyFingerprint() = %q, want %q", got, want)
	}
	if !e.RemoteIPv6() {
		t.Fatal("RemoteIPv6 did not preserve Prepare's Info snapshot")
	}
}

func TestPrepareEnforcesPinnedHostKey(t *testing.T) {
	pinnedKey := newMobileTestPublicKey(t)
	pin := gossh.FingerprintSHA256(pinnedKey)
	coreEngine := &fakeCoreEngine{done: make(chan struct{})}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(func() { _ = e.Stop() })
	if _, err := e.Prepare(&MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p", HostKeyPin: pin}, nil); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	callback := coreEngine.config.SSH.HostKeyCallback.Callback
	if err := callback("test.invalid:22", nil, pinnedKey); err != nil {
		t.Fatalf("pinned callback rejected matching key: %v", err)
	}
	changedKey := newMobileTestPublicKey(t)
	err := callback("test.invalid:22", nil, changedKey)
	if err == nil || !strings.Contains(err.Error(), "host key changed") ||
		!strings.Contains(err.Error(), gossh.FingerprintSHA256(changedKey)) ||
		!strings.Contains(err.Error(), "clear the host key pin") {
		t.Fatalf("changed-key error = %v, want fingerprints and clear-pin guidance", err)
	}
}

func newMobileTestPublicKey(t *testing.T) gossh.PublicKey {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate test key: %v", err)
	}
	key, err := gossh.NewPublicKey(public)
	if err != nil {
		t.Fatalf("convert test public key: %v", err)
	}
	return key
}

// fakeCoreEngine isolates the mobile wrapper's lifecycle decisions from the
// real network.
type fakeCoreEngine struct {
	config       core.Config
	prepared     bool
	started      bool
	closed       bool
	closeCalls   atomic.Int32
	duplicateErr error
	done         chan struct{}
	closeOnce    sync.Once
	waitErr      error
	runtime      core.Runtime
	startStarted chan struct{}
	startRelease chan struct{}
	closeStarted chan struct{}
	closeRelease chan struct{}
}

func (f *fakeCoreEngine) Prepare(_ context.Context, cfg core.Config, _ core.SocketProtector) (core.Info, error) {
	f.config = cfg
	if f.prepared {
		return core.Info{}, f.duplicateErr
	}
	f.prepared = true
	return core.Info{DNSServers: []string{"1.1.1.1"}, RemoteIPv6: true}, nil
}

func (f *fakeCoreEngine) Start(runtime core.Runtime) error {
	if f.closed {
		return errors.New("Prepare must succeed before Start")
	}
	if f.started {
		return core.ErrAlreadyStarted
	}
	f.started = true
	f.runtime = runtime
	if f.startStarted != nil {
		close(f.startStarted)
	}
	if f.startRelease != nil {
		<-f.startRelease
	}
	return nil
}

func (f *fakeCoreEngine) Done() <-chan struct{} { return f.done }
func (f *fakeCoreEngine) Wait() error {
	<-f.done
	return f.waitErr
}
func (f *fakeCoreEngine) Close() error {
	f.closeOnce.Do(func() {
		if f.closeStarted != nil {
			close(f.closeStarted)
		}
		if f.closeRelease != nil {
			<-f.closeRelease
		}
		f.closed = true
		f.closeCalls.Add(1)
		if f.runtime.TUN != nil {
			_ = f.runtime.TUN.Close()
		}
		close(f.done)
	})
	return nil
}

func TestDuplicatePrepareKeepsOriginalSessionUsable(t *testing.T) {
	originalNewFileConn := newFileConn
	t.Cleanup(func() { newFileConn = originalNewFileConn })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	newFileConn = func(int, int) (net.Conn, error) { return left, nil }

	coreEngine := &fakeCoreEngine{
		duplicateErr: core.ErrAlreadyPrepared,
		done:         make(chan struct{}),
	}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(func() { _ = e.Stop() })
	cfg := &MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p"}
	if dns, err := e.Prepare(cfg, nil); err != nil || dns != "1.1.1.1" {
		t.Fatalf("first Prepare = %q, %v; want a usable prepared session", dns, err)
	}
	if _, err := e.Prepare(cfg, nil); !errors.Is(err, core.ErrAlreadyPrepared) {
		t.Fatalf("duplicate Prepare error = %v, want ErrAlreadyPrepared", err)
	}
	if coreEngine.closeCalls.Load() != 0 {
		t.Fatal("duplicate Prepare destroyed the original session")
	}
	if err := e.Start(7, 1500, nil); err != nil {
		t.Fatalf("Start after duplicate Prepare: %v", err)
	}
	if !coreEngine.started {
		t.Fatal("original session was not usable after duplicate Prepare")
	}
}

type overlappingPrepareCore struct {
	firstStarted chan struct{}
	releaseFirst chan struct{}
	calls        atomic.Int32
	closeCalls   atomic.Int32
	done         chan struct{}
	closeOnce    sync.Once
}

func (f *overlappingPrepareCore) Prepare(context.Context, core.Config, core.SocketProtector) (core.Info, error) {
	if f.calls.Add(1) == 1 {
		close(f.firstStarted)
		<-f.releaseFirst
		return core.Info{DNSServers: []string{"1.1.1.1"}, RemoteIPv6: true}, nil
	}
	return core.Info{}, errors.New("overlapping dial failed")
}

func (f *overlappingPrepareCore) Start(core.Runtime) error { return nil }
func (f *overlappingPrepareCore) Done() <-chan struct{}    { return f.done }
func (f *overlappingPrepareCore) Wait() error {
	<-f.done
	return nil
}
func (f *overlappingPrepareCore) Close() error {
	f.closeOnce.Do(func() {
		f.closeCalls.Add(1)
		close(f.done)
	})
	return nil
}

func TestOverlappingPrepareFailureDoesNotCloseSuccessfulSession(t *testing.T) {
	coreEngine := &overlappingPrepareCore{
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
		done:         make(chan struct{}),
	}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(func() { _ = e.Stop() })
	cfg := &MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p"}

	firstResult := make(chan error, 1)
	go func() {
		_, err := e.Prepare(cfg, nil)
		firstResult <- err
	}()
	<-coreEngine.firstStarted
	if _, err := e.Prepare(cfg, nil); err == nil {
		t.Fatal("overlapping Prepare unexpectedly succeeded")
	}
	close(coreEngine.releaseFirst)
	if err := <-firstResult; err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	if got := coreEngine.closeCalls.Load(); got != 0 {
		t.Fatalf("failed overlapping Prepare closed the successful session %d time(s)", got)
	}
}

func TestStopBeforeStart(t *testing.T) {
	e := NewEngine()
	if err := e.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := e.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestInstallLogHookIdempotent(t *testing.T) {
	InstallLogHook()
	InstallLogHook()
	log.Info("mobile hook idempotence probe")
	logs := GetLogs()
	if n := strings.Count(logs, "mobile hook idempotence probe"); n != 1 {
		t.Fatalf("hook must fire exactly once, got %d copies", n)
	}
}

type noopListener struct{}

func (noopListener) OnConnected()          {}
func (noopListener) OnDisconnected(string) {}

type noopProtector struct{}

func (noopProtector) Protect(fd int32) error { return nil }

var (
	_ EventListener   = noopListener{}
	_ SocketProtector = noopProtector{}
)
