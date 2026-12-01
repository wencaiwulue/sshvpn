package mobile

import (
	"fmt"
	"net"
	"strings"
	"testing"

	log "github.com/sirupsen/logrus"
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
func TestPrepareNilConfig(t *testing.T) {
	e := NewEngine()
	if _, err := e.Prepare(nil, nil); err == nil {
		t.Fatal("expected error for nil config")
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
