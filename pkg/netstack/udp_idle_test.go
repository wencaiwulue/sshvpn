package netstack

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

const (
	testUDPIdleTimeout   = time.Second
	testUDPIdleReapLimit = 2 * time.Second
)

func useShortUDPIdleTimeout(t *testing.T) {
	t.Helper()
	old := udpIdleTimeout
	udpIdleTimeout = testUDPIdleTimeout
	t.Cleanup(func() { udpIdleTimeout = old })
}

func newSilentUDPTarget(t *testing.T) (*net.UDPConn, <-chan []byte) {
	t.Helper()
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	received := make(chan []byte, 16)
	go func() {
		buf := make([]byte, MaxDatagram)
		for {
			n, _, err := target.ReadFromUDP(buf)
			if err != nil {
				return
			}
			select {
			case received <- append([]byte(nil), buf[:n]...):
			default:
			}
		}
	}()
	return target, received
}

func dialCapturedUDP(target *net.UDPConn, conns chan<- *net.UDPConn) DirectDialer {
	return func(_ context.Context, _, _ string) (net.Conn, error) {
		conn, err := net.DialUDP("udp4", nil, target.LocalAddr().(*net.UDPAddr))
		if err == nil {
			conns <- conn
		}
		return conn, err
	}
}

func waitUDPRemoteClosed(t *testing.T, remote *net.UDPConn) {
	t.Helper()
	deadline := time.Now().Add(testUDPIdleReapLimit)
	for {
		// A zero-length write probes the actual direct socket without passing
		// through idleConn, so the probe itself cannot extend the idle deadline.
		_, err := remote.Write(nil)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			t.Fatalf("probe direct UDP remote: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("idle UDP flow did not close its direct remote connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitDatagram(t *testing.T, received <-chan []byte, want string) {
	t.Helper()
	select {
	case got := <-received:
		if string(got) != want {
			t.Fatalf("target received %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("target did not receive %q", want)
	}
}

func TestServeUDPConnIdleFlowReaped(t *testing.T) {
	useShortUDPIdleTimeout(t)
	target, received := newSilentUDPTarget(t)
	remoteConn := make(chan *net.UDPConn, 1)
	_, ch, flow := newUDPForwarderTestStack(t, dialCapturedUDP(target, remoteConn), nil)
	flow.dstPort = uint16(target.LocalAddr().(*net.UDPAddr).Port)

	injectUDPTestDatagram(ch, flow, []byte("one datagram"))
	waitDatagram(t, received, "one datagram")
	var remote *net.UDPConn
	select {
	case remote = <-remoteConn:
	case <-time.After(2 * time.Second):
		t.Fatal("direct UDP flow was not dialed")
	}
	defer remote.Close()

	// No traffic follows in either direction. Reaping the remote also proves
	// serveUDPConn's read loop returned; its existing defers close the gVisor
	// endpoint and unblock the opposite copier.
	waitUDPRemoteClosed(t, remote)
}

func TestServeUDPConnTunnelIdleFlowReaped(t *testing.T) {
	useShortUDPIdleTimeout(t)
	remote, peer := net.Pipe()
	defer peer.Close()
	dialer := TunnelDialer(func(context.Context) (net.Conn, error) {
		return remote, nil
	})
	_, ch, flow := newUDPForwarderTestStackWithRouter(t, staticRouter{direct: false}, dialer, nil, nil)
	flow.dstPort = 5353

	injectUDPTestDatagram(ch, flow, []byte("one tunnel datagram"))
	_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := ReadProxyInfo(peer); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDatagram(peer)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "one tunnel datagram" {
		t.Fatalf("tunnel peer received %q", got)
	}

	_ = peer.SetReadDeadline(time.Now().Add(testUDPIdleReapLimit))
	if _, err := ReadDatagram(peer); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle framed tunnel UDP flow was not reaped: %v", err)
	}
}

func TestHandleUDPStreamIdleFlowReaped(t *testing.T) {
	useShortUDPIdleTimeout(t)
	target, received := newSilentUDPTarget(t)
	a, b := net.Pipe()
	defer a.Close()
	id := testID("127.0.0.1", uint16(target.LocalAddr().(*net.UDPAddr).Port))
	done := make(chan struct{})
	go func() {
		HandleUDPStream(b, id)
		close(done)
	}()

	if err := WriteDatagram(a, []byte("one server datagram")); err != nil {
		t.Fatal(err)
	}
	waitDatagram(t, received, "one server datagram")
	select {
	case <-done:
	case <-time.After(testUDPIdleReapLimit):
		t.Fatal("idle server UDP flow was not reaped")
	}
}

func TestHandleUDPStreamZeroLengthKeepalivesPreventIdleReaping(t *testing.T) {
	useShortUDPIdleTimeout(t)
	target, received := newSilentUDPTarget(t)
	udpConn, err := net.DialUDP("udp4", nil, target.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	remote := newControlledDeadlineConn(udpConn, testUDPIdleTimeout)

	a, b := net.Pipe()
	defer a.Close()
	done := make(chan struct{})
	go func() {
		// The stream-side deadline is irrelevant to this server-remote regression;
		// disabling it keeps host scheduling delays out of the virtual idle clock.
		handleUDPStream(streamWithoutReadDeadlines{Conn: b}, remote)
		close(done)
	}()

	// These real-time guards only prevent a broken relay from hanging the test;
	// they are deliberately unrelated to the virtual idle-deadline assertion.
	const ioTimeout = 30 * time.Second
	select {
	case <-remote.reading:
	case <-time.After(ioTimeout):
		t.Fatal("server UDP flow did not start reading its remote connection")
	}

	// Advance virtual idle time by three quarters of a timeout before every
	// keepalive. Each empty datagram must reach the real UDP target and rearm the
	// remote deadline before the next advance. Six iterations span 4.5 idle
	// periods without making survival depend on wall-clock goroutine scheduling.
	const keepalives = 6
	for i := 0; i < keepalives; i++ {
		remote.advance(3 * testUDPIdleTimeout / 4)
		_ = a.SetWriteDeadline(time.Now().Add(ioTimeout))
		if err := WriteDatagram(a, nil); err != nil {
			t.Fatalf("write zero-length keepalive %d: %v", i, err)
		}
		select {
		case got := <-received:
			if len(got) != 0 {
				t.Fatalf("target received %q, want an empty datagram", got)
			}
		case <-done:
			t.Fatalf("active flow was reaped before zero-length keepalive %d", i)
		case <-time.After(ioTimeout):
			t.Fatalf("target did not receive zero-length keepalive %d", i)
		}
		select {
		case <-done:
			t.Fatal("active flow was reaped despite zero-length UDP keepalives")
		default:
		}
	}

	_ = a.Close()
	select {
	case <-done:
	case <-time.After(ioTimeout):
		t.Fatal("server UDP flow did not terminate after stream close")
	}
}

// streamWithoutReadDeadlines keeps the tunnel side of the relay open while the
// test independently controls the remote side's idle clock.
type streamWithoutReadDeadlines struct {
	net.Conn
}

func (streamWithoutReadDeadlines) SetReadDeadline(time.Time) error { return nil }

// controlledDeadlineConn delivers writes through a real UDP socket but models
// read deadlines with virtual time. A silent target leaves Read blocked until
// the test advances past the current deadline or closes the connection.
type controlledDeadlineConn struct {
	*net.UDPConn
	timeout time.Duration

	mu        sync.Mutex
	remaining time.Duration
	armed     bool
	changed   chan struct{}
	reading   chan struct{}
	closed    chan struct{}
	readOnce  sync.Once
	closeOnce sync.Once
}

func newControlledDeadlineConn(conn *net.UDPConn, timeout time.Duration) *controlledDeadlineConn {
	return &controlledDeadlineConn{
		UDPConn: conn,
		timeout: timeout,
		changed: make(chan struct{}),
		reading: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (c *controlledDeadlineConn) SetReadDeadline(deadline time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = !deadline.IsZero()
	c.remaining = c.timeout
	c.signalLocked()
	return nil
}

func (c *controlledDeadlineConn) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed {
		c.remaining -= d
	}
	c.signalLocked()
}

func (c *controlledDeadlineConn) signalLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *controlledDeadlineConn) Read([]byte) (int, error) {
	c.readOnce.Do(func() { close(c.reading) })
	for {
		c.mu.Lock()
		if c.armed && c.remaining <= 0 {
			c.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-c.closed:
			return 0, net.ErrClosed
		}
	}
}

func (c *controlledDeadlineConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.UDPConn.Close()
	})
	return err
}

func TestServeUDPConnActiveTrafficPreventsIdleFlowReaping(t *testing.T) {
	useShortUDPIdleTimeout(t)
	const activeDatagrams = 25
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	go func() {
		buf := make([]byte, MaxDatagram)
		_, addr, err := target.ReadFromUDP(buf)
		if err != nil {
			return
		}
		for i := 0; i < activeDatagrams; i++ {
			if _, err := target.WriteToUDP([]byte(fmt.Sprintf("active-%d", i)), addr); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()

	remoteConn := make(chan *net.UDPConn, 1)
	_, ch, flow := newUDPForwarderTestStack(t, dialCapturedUDP(target, remoteConn), nil)
	flow.dstPort = uint16(target.LocalAddr().(*net.UDPAddr).Port)
	injectUDPTestDatagram(ch, flow, []byte("start active flow"))

	// One request triggers ongoing replies for substantially longer than the
	// idle timeout. Every incoming datagram must rearm the remote read deadline.
	for i := 0; i < activeDatagrams; i++ {
		got, ok := readUDPTestResponse(ch, flow, 3*time.Second)
		want := fmt.Sprintf("active-%d", i)
		if !ok || string(got) != want {
			t.Fatalf("active flow response %d = %q, %v; want %q, true", i, got, ok, want)
		}
	}
	var remote *net.UDPConn
	select {
	case remote = <-remoteConn:
	case <-time.After(2 * time.Second):
		t.Fatal("active direct flow has no remote connection")
	}
	defer remote.Close()

	// The peer is quiet now, and no goroutine reads its socket, so zero-length
	// close probes cannot generate returning traffic.
	waitUDPRemoteClosed(t, remote)
}
