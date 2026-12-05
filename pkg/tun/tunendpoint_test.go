package tun

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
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

type panicConn struct {
	*errConn
}

func (c *panicConn) Read([]byte) (int, error) {
	panic("read panic")
}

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

func (h *captureHook) matching(substr string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var matches []string
	for _, message := range h.entries {
		if strings.Contains(message, substr) {
			matches = append(matches, message)
		}
	}
	return matches
}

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

func TestTunEndpointCloseBeforeAttachJoinsActor(t *testing.T) {
	conn := newErrConn()
	link, _ := NewTunEndpoint(context.Background(), conn, 1500)
	ep := link.(*tunEndpoint)
	t.Cleanup(func() {
		ep.Close()
		_ = conn.Close()
		ep.Wait()
	})

	liveWait := make(chan struct{})
	go func() {
		ep.Wait()
		close(liveWait)
	}()
	select {
	case <-liveWait:
	case <-time.After(time.Second):
		t.Fatal("Wait blocked for a live never-attached endpoint")
	}

	releaseWorker := make(chan struct{})
	workerExited := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWorker) }) }
	defer release()
	if !ep.actor.Go("test-pre-attach-worker", func(ctx context.Context) {
		<-ctx.Done()
		<-releaseWorker
		close(workerExited)
	}) {
		t.Fatal("could not install pre-Attach worker")
	}
	ep.Close()
	waited := make(chan struct{})
	go func() {
		ep.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("Wait returned before the closed pre-Attach actor exited")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("Wait did not join the closed pre-Attach actor")
	}
	select {
	case <-workerExited:
	default:
		t.Fatal("Wait returned before the pre-Attach worker exited")
	}
}

func TestTunEndpointWaitJoinsBothPumps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := newErrConn()
	ep, _ := NewTunEndpoint(ctx, conn, 1500)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	ep.Attach(nil)
	waited := make(chan struct{})
	go func() {
		ep.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("Wait returned with both pumps blocked")
	case <-time.After(50 * time.Millisecond):
	}
	ep.Close()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("Wait did not join both pumps")
	}
}

func TestTunEndpointReportsPumpPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &panicConn{errConn: newErrConn()}
	ep, dead := NewTunEndpoint(ctx, conn, 1500)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	ep.Attach(nil)

	select {
	case <-dead:
	case <-time.After(time.Second):
		t.Fatal("dead channel did not close after the read pump panicked")
	}
	ep.Wait()
	var panicErr *lifecycle.PanicError
	if err := ep.(*tunEndpoint).TerminalError(); !errors.As(err, &panicErr) {
		t.Fatalf("TerminalError() = %v, want *lifecycle.PanicError", err)
	}
	if panicErr.Value != "read panic" {
		t.Fatalf("panic value = %v, want read panic", panicErr.Value)
	}
}

func TestTunEndpointTerminalErrorOnNormalCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := newErrConn()
	ep, _ := NewTunEndpoint(ctx, conn, 1500)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	ep.Attach(nil)

	ep.Close()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	ep.Wait()
	if err := ep.(*tunEndpoint).TerminalError(); err != nil {
		t.Fatalf("TerminalError() after normal cancellation = %v, want nil", err)
	}
}

// TestTunPumpsExitGracefullyOnConnClose is the regression test for the
// log.Fatalf-in-the-data-path bug: closing the TUN conn while the run
// context is still live used to kill the whole process (fatal on the read
// pump AND on the write pump). The test process surviving past both error
// paths IS the assertion; the log capture proves the error branches were
// actually executed, and Wait proves both pumps returned.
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

	writeConn := newErrConn()
	writeEp, _ := NewTunEndpoint(ctx, writeConn, 1500)
	t.Cleanup(func() {
		writeEp.Close()
		if err := writeConn.Close(); err != nil {
			t.Errorf("close write conn: %v", err)
		}
		writeEp.Wait()
	})
	// Attach starts both pump goroutines (queue->tun and tun->dispatcher).
	// A nil dispatcher is what the stack passes when the NIC is removed.
	writeEp.Attach(nil)

	// Write path: queue one packet; the pump's tun.Write must fail against
	// the closed device. Pre-fix this was log.Fatalf.
	var list stack.PacketBufferList
	list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData([]byte{0x45, 0, 0, 0, 0, 0, 0, 0}),
	}))
	if n, err := writeEp.WritePackets(list); n != 1 && err != nil {
		t.Fatalf("queueing packet failed: n=%d err=%v", n, err)
	}
	if _, ok := h.waitUntil("failed to write data to tun device", 5*time.Second); !ok {
		t.Fatal("write pump error branch never logged (pump did not observe the failing Write)")
	}
	writeEp.Close()
	if err := writeConn.Close(); err != nil {
		t.Fatalf("close write conn: %v", err)
	}
	writeEp.Wait()

	// Use a fresh endpoint for the read path: the first pump's death now
	// cancels its sibling, so it cannot also exercise the live-context branch.
	conn := newErrConn()
	ep, _ := NewTunEndpoint(ctx, conn, 1500)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	ep.Attach(nil)

	// Read path: close the conn while the context is still live. Pre-fix
	// this was log.Fatalf (ctx.Err() == nil branch).
	if err := conn.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	if _, ok := h.waitUntil("read from tun failed", 5*time.Second); !ok {
		t.Fatal("read pump error branch never logged (pump did not observe the closed conn)")
	}

	ep.Close()
	if err := conn.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	ep.Wait()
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
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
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
	t.Cleanup(func() {
		writeEp.Close()
		if err := writeConn.Close(); err != nil {
			t.Errorf("close write conn: %v", err)
		}
		writeEp.Wait()
	})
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

type pumpTUNDevice struct {
	recordingTUNDevice
	closed         chan struct{}
	closeOnce      sync.Once
	mu             sync.Mutex
	packets        [][]byte
	notify         chan struct{}
	failNextWrite  error
	shortNextWrite bool
}

func newPumpTUNDevice(mtu int) *pumpTUNDevice {
	d := &pumpTUNDevice{closed: make(chan struct{}), notify: make(chan struct{}, 8)}
	d.mtu = mtu
	return d
}

func (d *pumpTUNDevice) Read([]byte, int) (int, error) {
	<-d.closed
	return 0, net.ErrClosed
}

func (d *pumpTUNDevice) Write(buf []byte, offset int) (int, error) {
	d.mu.Lock()
	err := d.failNextWrite
	short := d.shortNextWrite
	d.failNextWrite = nil
	d.shortNextWrite = false
	if err == nil && !short {
		d.packets = append(d.packets, append([]byte(nil), buf[offset:]...))
	}
	d.mu.Unlock()
	if err != nil || short {
		return 0, err
	}
	select {
	case d.notify <- struct{}{}:
	default:
	}
	return len(buf) - offset, nil
}

func (d *pumpTUNDevice) Close() error {
	d.closeOnce.Do(func() { close(d.closed) })
	return nil
}

func (d *pumpTUNDevice) writtenPackets() [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][]byte(nil), d.packets...)
}

func TestTunEndpointDropsOversizedPacketAndContinues(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newPumpTUNDevice(9000)
	conn := &tunConn{ifce: d}
	ep, dead := NewTunEndpoint(ctx, conn, 9000)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	ep.Attach(nil)

	oversized := bytes.Repeat([]byte{0x41}, 9001)
	valid := bytes.Repeat([]byte{0x42}, 1500)
	for _, packet := range [][]byte{oversized, valid} {
		var list stack.PacketBufferList
		list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
			Payload: buffer.MakeWithData(packet),
		}))
		if n, err := ep.WritePackets(list); n != 1 || err != nil {
			t.Fatalf("queueing packet: n=%d err=%v", n, err)
		}
	}

	deadline := time.After(3 * time.Second)
	for len(d.writtenPackets()) == 0 {
		select {
		case <-dead:
			t.Fatal("oversized packet terminated the endpoint write pump")
		case <-deadline:
			t.Fatal("valid packet after oversized packet was not written")
		case <-d.notify:
		}
	}
	packets := d.writtenPackets()
	if len(packets) != 1 || !bytes.Equal(packets[0], valid) {
		t.Fatalf("device received packet lengths %v, want only the valid %d-byte packet", packetLengths(packets), len(valid))
	}
	select {
	case <-dead:
		t.Fatal("endpoint died after a per-packet write error")
	default:
	}
}

func TestTunEndpointRateLimitsPacketDropWarnings(t *testing.T) {
	hook := &captureHook{notify: make(chan struct{}, 16)}
	levelHooks := make(map[log.Level][]log.Hook)
	for _, level := range log.AllLevels {
		levelHooks[level] = []log.Hook{hook}
	}
	oldHooks := log.StandardLogger().ReplaceHooks(levelHooks)
	defer log.StandardLogger().ReplaceHooks(oldHooks)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	device := newPumpTUNDevice(1500)
	conn := &tunConn{ifce: device, mtu: 1500}
	ep, dead := NewTunEndpoint(ctx, conn, 1500)
	t.Cleanup(func() {
		ep.Close()
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
		ep.Wait()
	})
	now := time.Unix(100, 0)
	endpoint := ep.(*tunEndpoint)
	endpoint.dropLogNow = func() time.Time { return now }
	ep.Attach(nil)

	queuePacket := func(payload []byte) {
		t.Helper()
		var list stack.PacketBufferList
		list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
			Payload: buffer.MakeWithData(payload),
		}))
		if n, err := ep.WritePackets(list); n != 1 || err != nil {
			t.Fatalf("queueing packet: n=%d err=%v", n, err)
		}
	}
	oversized := bytes.Repeat([]byte{0x41}, 1501)
	valid := bytes.Repeat([]byte{0x42}, 1200)
	for i := 0; i < 5; i++ {
		queuePacket(oversized)
	}
	queuePacket(valid)

	deadline := time.After(3 * time.Second)
	for len(device.writtenPackets()) == 0 {
		select {
		case <-dead:
			t.Fatal("packet errors terminated the endpoint")
		case <-deadline:
			t.Fatal("valid packet after dropped packets was not written")
		case <-device.notify:
		}
	}
	warnings := hook.matching("packet too large")
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings for a five-packet drop burst, want 1: %v", len(warnings), warnings)
	}
	if !strings.Contains(warnings[0], "dropped 1 packet") {
		t.Fatalf("first warning does not report its aggregate count: %q", warnings[0])
	}

	// The next drop after the interval logs the four suppressed drops plus
	// itself. It does not emit another warning for each queued packet.
	now = now.Add(packetDropLogInterval)
	queuePacket(oversized)
	queuePacket(valid)
	for len(device.writtenPackets()) < 2 {
		select {
		case <-dead:
			t.Fatal("packet errors terminated the endpoint")
		case <-time.After(3 * time.Second):
			t.Fatal("valid packet after aggregated drop was not written")
		case <-device.notify:
		}
	}
	warnings = hook.matching("packet too large")
	if len(warnings) != 2 || !strings.Contains(warnings[1], "dropped 5 packet") {
		t.Fatalf("aggregated warnings = %v, want a second warning reporting 5 drops", warnings)
	}
}

func TestTunEndpointDropsShortWriteAndPacketOSErrors(t *testing.T) {
	tests := []struct {
		name  string
		short bool
		err   error
	}{
		{name: "short write", short: true},
		{name: "invalid packet", err: syscall.EINVAL},
		{name: "message too large", err: syscall.EMSGSIZE},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := newPumpTUNDevice(1500)
			d.shortNextWrite = test.short
			d.failNextWrite = test.err
			conn := &tunConn{ifce: d, mtu: 1500}
			ep, dead := NewTunEndpoint(ctx, conn, 1500)
			t.Cleanup(func() {
				ep.Close()
				if err := conn.Close(); err != nil {
					t.Errorf("close conn: %v", err)
				}
				ep.Wait()
			})
			ep.Attach(nil)

			dropped := bytes.Repeat([]byte{0x41}, 100)
			valid := bytes.Repeat([]byte{0x42}, 1200)
			for _, packet := range [][]byte{dropped, valid} {
				var list stack.PacketBufferList
				list.PushBack(stack.NewPacketBuffer(stack.PacketBufferOptions{
					Payload: buffer.MakeWithData(packet),
				}))
				if n, err := ep.WritePackets(list); n != 1 || err != nil {
					t.Fatalf("queueing packet: n=%d err=%v", n, err)
				}
			}

			deadline := time.After(3 * time.Second)
			for len(d.writtenPackets()) == 0 {
				select {
				case <-dead:
					t.Fatal("per-packet write error terminated the endpoint")
				case <-deadline:
					t.Fatal("valid packet after per-packet error was not written")
				case <-d.notify:
				}
			}
			packets := d.writtenPackets()
			if len(packets) != 1 || !bytes.Equal(packets[0], valid) {
				t.Fatalf("device received packet lengths %v, want only the valid packet", packetLengths(packets))
			}
			select {
			case <-dead:
				t.Fatal("endpoint died after a per-packet write error")
			default:
			}
		})
	}
}

func TestTunConnWriteUsesMTUUpdatedThroughEndpoint(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newPumpTUNDevice(1500)
	conn := &tunConn{ifce: d, mtu: 1500}
	ep, _ := NewTunEndpoint(ctx, conn, 1500)
	defer ep.Close()

	ep.SetMTU(9000)
	payload := bytes.Repeat([]byte{0x42}, 2000)
	n, err := conn.Write(payload)
	if err != nil {
		t.Fatalf("write after SetMTU(9000): %v", err)
	}
	if n != len(payload) {
		t.Fatalf("write returned n=%d, want %d", n, len(payload))
	}
	packets := d.writtenPackets()
	if len(packets) != 1 || !bytes.Equal(packets[0], payload) {
		t.Fatalf("device received packet lengths %v, want the 2000-byte packet", packetLengths(packets))
	}
}

func packetLengths(packets [][]byte) []int {
	lengths := make([]int, len(packets))
	for i := range packets {
		lengths[i] = len(packets[i])
	}
	return lengths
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
