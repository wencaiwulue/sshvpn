package tun

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

// errConn simulates a tunConn whose backing device is closed underneath the
// endpoint: Read blocks until Close and then fails, and every Write fails.
type errConn struct {
	mu     sync.Mutex
	closed chan struct{}
}

func newErrConn() *errConn { return &errConn{closed: make(chan struct{})} }

func (c *errConn) Read(b []byte) (int, error) {
	<-c.closed
	return 0, errors.New("tun device closed")
}

func (c *errConn) Write(b []byte) (int, error) {
	return 0, errors.New("tun device closed")
}

func (c *errConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

func (c *errConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (c *errConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (c *errConn) SetDeadline(time.Time) error      { return nil }
func (c *errConn) SetReadDeadline(time.Time) error  { return nil }
func (c *errConn) SetWriteDeadline(time.Time) error { return nil }

// captureHook records every logrus entry fired during a test.
type captureHook struct {
	mu      sync.Mutex
	entries []string
	notify  chan struct{}
}

func (h *captureHook) Fire(entry *log.Entry) error {
	h.mu.Lock()
	h.entries = append(h.entries, entry.Message)
	h.mu.Unlock()
	select {
	case h.notify <- struct{}{}:
	default:
	}
	return nil
}

func (h *captureHook) Levels() []log.Level { return log.AllLevels }

// waitUntil returns the first entry containing substr, or false on timeout.
func (h *captureHook) waitUntil(substr string, timeout time.Duration) (string, bool) {
	deadline := time.After(timeout)
	for {
		h.mu.Lock()
		for _, m := range h.entries {
			if strings.Contains(m, substr) {
				h.mu.Unlock()
				return m, true
			}
		}
		h.mu.Unlock()
		select {
		case <-deadline:
			return "", false
		case <-h.notify:
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// TestTunPumpsExitGracefullyOnConnClose is the regression test for the
// log.Fatalf-in-the-data-path bug: closing the TUN conn while the run
// context is still live used to kill the whole process (fatal on the read
// pump AND on the write pump). The test process surviving past both error
// paths IS the assertion; the log capture proves the error branches were
// actually executed, and the goroutine count proves both pumps returned.
func TestTunPumpsExitGracefullyOnConnClose(t *testing.T) {
	h := &captureHook{notify: make(chan struct{}, 8)}
	lvlHooks := make(map[log.Level][]log.Hook)
	for _, lvl := range log.AllLevels {
		lvlHooks[lvl] = []log.Hook{h}
	}
	old := log.StandardLogger().ReplaceHooks(lvlHooks)
	defer log.StandardLogger().ReplaceHooks(old)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := newErrConn()
	before := runtime.NumGoroutine()
	ep, _ := NewTunEndpoint(ctx, conn, 1500)
	// Attach starts both pump goroutines (queue->tun and tun->dispatcher).
	// A nil dispatcher is what the stack passes when the NIC is removed.
	ep.Attach(nil)

	// Write path: queue one packet; the pump's tun.Write must fail against
	// the closed device. Pre-fix this was log.Fatalf.
	var list stack.PacketBufferList
	list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData([]byte{0x45, 0, 0, 0, 0, 0, 0, 0}),
	}))
	if n, err := ep.WritePackets(list); n != 1 && err != nil {
		t.Fatalf("queueing packet failed: n=%d err=%v", n, err)
	}
	if _, ok := h.waitUntil("failed to write data to tun device", 5*time.Second); !ok {
		t.Fatal("write pump error branch never logged (pump did not observe the failing Write)")
	}

	// Read path: close the conn while the context is still live. Pre-fix
	// this was log.Fatalf (ctx.Err() == nil branch).
	if err := conn.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	if _, ok := h.waitUntil("read from tun failed", 5*time.Second); !ok {
		t.Fatal("read pump error branch never logged (pump did not observe the closed conn)")
	}

	// Both pump goroutines must have returned (process alive + goroutine
	// count back to baseline).
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("pump goroutines did not exit: %d goroutines before, %d after", before, after)
	}
}

// TestTunEndpointDeadFiresOnPumpExit pins the link-death wiring at the tun
// layer (I1): whichever pump exits first must close the endpoint's dead
// channel, so the engine can observe a revoked TUN fd even while the tunnel
// session and the run context are still alive.
func TestTunEndpointDeadFiresOnPumpExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Read pump: closing the conn under a live context kills the pump.
	conn := newErrConn()
	ep, dead := NewTunEndpoint(ctx, conn, 1500)
	ep.Attach(nil)
	select {
	case <-dead:
		t.Fatal("dead must not fire while the link is healthy")
	case <-time.After(100 * time.Millisecond):
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	select {
	case <-dead:
	case <-time.After(5 * time.Second):
		t.Fatal("dead channel did not close after the read pump died")
	}

	// Write pump: a failing tun.Write kills the pump on its own.
	writeConn := newErrConn()
	writeEp, writeDead := NewTunEndpoint(ctx, writeConn, 1500)
	writeEp.Attach(nil)
	var list stack.PacketBufferList
	list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData([]byte{0x45, 0, 0, 0, 0, 0, 0, 0}),
	}))
	if n, err := writeEp.WritePackets(list); n != 1 && err != nil {
		t.Fatalf("queueing packet failed: n=%d err=%v", n, err)
	}
	select {
	case <-writeDead:
	case <-time.After(5 * time.Second):
		t.Fatal("dead channel did not close after the write pump died")
	}
}

// TestTunEndpointMTUFromConstructor pins the M4 plumbing at the tun layer:
// the endpoint's MTU() must report the caller-supplied value (the engine's
// Config.MTU / the VpnService MTU), not a hard-coded constant — gVisor sizes
// its segments from it, and oversized frames are dropped silently by the
// kernel.
func TestTunEndpointMTUFromConstructor(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, mtu := range []uint32{1280, 1451, 1500} {
		ep, _ := NewTunEndpoint(ctx, newErrConn(), mtu)
		if got := ep.MTU(); got != mtu {
			t.Fatalf("MTU() = %d, want %d", got, mtu)
		}
	}
}

func TestTunEndpointMTUConcurrentAccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ep, _ := NewTunEndpoint(ctx, newErrConn(), 1500)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			ep.SetMTU(uint32(1280 + i%221))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			_ = ep.MTU()
		}
	}()
	wg.Wait()
}
