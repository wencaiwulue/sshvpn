package mobile

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"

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
	l := &noopListener{}
	if err := e.Start(-1, 1500, l); err == nil {
		t.Fatal("expected error for fd -1")
	}
}

// Engine.Start must close a successfully wrapped fd exactly once when engine
// startup fails. The seam avoids requiring /dev/net/tun on the test host; the
// real net.Pipe conn verifies that Close is executed, not merely requested.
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

type closeCountingConn struct {
	net.Conn
	closes int
}

func (c *closeCountingConn) Close() error {
	c.closes++
	return c.Conn.Close()
}

// TestPrepareNilConfig: the pointer parameter is reachable from Java as a
// null reference — it must fail cleanly, not panic (and must not dial).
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
	if _, err := e.Prepare(nil, nil); err == nil {
		t.Fatal("expected error for nil config")
	}
}

func TestPrepareCapturesUnpinnedHostKeyForTOFU(t *testing.T) {
	coreEngine := &fakeCoreEngine{done: make(chan error, 1)}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(e.Stop)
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
}

func TestPrepareEnforcesPinnedHostKey(t *testing.T) {
	pinnedKey := newMobileTestPublicKey(t)
	pin := gossh.FingerprintSHA256(pinnedKey)
	coreEngine := &fakeCoreEngine{done: make(chan error, 1)}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(e.Stop)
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

// fakeCoreEngine isolates the mobile wrapper's cleanup decision from the real
// network. The engine e2e suite separately proves that a rejected duplicate
// leaves a real yamux session usable; this test proves mobile preserves it.
type fakeCoreEngine struct {
	config       core.Config
	prepared     bool
	started      bool
	closed       bool
	closeCalls   int
	duplicateErr error
	done         chan error
}

func (f *fakeCoreEngine) Prepare(_ context.Context, cfg core.Config, _ core.SocketProtector) error {
	f.config = cfg
	if f.prepared {
		return f.duplicateErr
	}
	f.prepared = true
	return nil
}
func (f *fakeCoreEngine) DnsServers() []string { return []string{"1.1.1.1"} }
func (f *fakeCoreEngine) RemoteIPv6() bool     { return true }
func (f *fakeCoreEngine) Start(net.Conn) error {
	if f.closed {
		return errors.New("Prepare must succeed before Start")
	}
	f.started = true
	return nil
}
func (f *fakeCoreEngine) Done() <-chan error { return f.done }
func (f *fakeCoreEngine) Stop()              {}
func (f *fakeCoreEngine) Close() {
	f.closed = true
	f.closeCalls++
}

func TestDuplicatePrepareKeepsOriginalSessionUsable(t *testing.T) {
	originalNewFileConn := newFileConn
	t.Cleanup(func() { newFileConn = originalNewFileConn })
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	newFileConn = func(int, int) (net.Conn, error) { return left, nil }

	coreEngine := &fakeCoreEngine{
		duplicateErr: core.ErrAlreadyPrepared,
		done:         make(chan error, 1),
	}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(e.Stop)
	cfg := &MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p"}
	if dns, err := e.Prepare(cfg, nil); err != nil || dns != "1.1.1.1" {
		t.Fatalf("first Prepare = %q, %v; want a usable prepared session", dns, err)
	}
	if _, err := e.Prepare(cfg, nil); !errors.Is(err, core.ErrAlreadyPrepared) {
		t.Fatalf("duplicate Prepare error = %v, want ErrAlreadyPrepared", err)
	}
	if coreEngine.closeCalls != 0 {
		t.Fatal("duplicate Prepare destroyed the original session")
	}
	if err := e.Start(7, 1500, nil); err != nil {
		t.Fatalf("Start after duplicate Prepare: %v", err)
	}
	if !coreEngine.started {
		t.Fatal("original session was not usable after duplicate Prepare")
	}
	coreEngine.done <- context.Canceled
}

type overlappingPrepareCore struct {
	firstStarted chan struct{}
	releaseFirst chan struct{}
	calls        atomic.Int32
	closeCalls   atomic.Int32
	done         chan error
}

func (f *overlappingPrepareCore) Prepare(context.Context, core.Config, core.SocketProtector) error {
	if f.calls.Add(1) == 1 {
		close(f.firstStarted)
		<-f.releaseFirst
		return nil
	}
	return errors.New("overlapping dial failed")
}
func (f *overlappingPrepareCore) DnsServers() []string { return []string{"1.1.1.1"} }

func (f *overlappingPrepareCore) RemoteIPv6() bool { return true }
func (f *overlappingPrepareCore) Start(net.Conn) error { return nil }
func (f *overlappingPrepareCore) Done() <-chan error   { return f.done }
func (f *overlappingPrepareCore) Stop()                {}
func (f *overlappingPrepareCore) Close()               { f.closeCalls.Add(1) }

func TestOverlappingPrepareFailureDoesNotCloseSuccessfulSession(t *testing.T) {
	coreEngine := &overlappingPrepareCore{
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
		done:         make(chan error, 1),
	}
	e := NewEngine()
	e.eng = coreEngine
	t.Cleanup(e.Stop)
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

// TestStopBeforeStart covers the Stop/Close composition: Stop on an engine
// that was only Prepared (or not even) must not panic and must leave the
// engine reusable-free (engine.Close is the abandoned-Prepare cleanup).
func TestStopBeforeStart(t *testing.T) {
	e := NewEngine()
	e.Stop() // never Prepared, never Started — must be a safe no-op
	e.Stop()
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
