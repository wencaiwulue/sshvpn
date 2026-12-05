package netstack

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

type routerFunc func(context.Context, string) (bool, error)

func (f routerFunc) Route(ctx context.Context, target string) (bool, error) {
	return f(ctx, target)
}

func TestFlowCloseCancelsAndJoinsDial(t *testing.T) {
	defer goleak.VerifyNone(t)
	local, peer := net.Pipe()
	defer peer.Close()
	dialStarted := make(chan struct{})
	dialExited := make(chan struct{})
	direct := DirectDialer(func(ctx context.Context, network, addr string) (net.Conn, error) {
		close(dialStarted)
		<-ctx.Done()
		close(dialExited)
		return nil, ctx.Err()
	})
	flow := newFlowActor(context.Background(), local, staticRouter{direct: true}, nil, direct, ProtoTCP, testEndpointID(), nil)
	<-dialStarted
	if err := flow.Close(); err != nil {
		t.Fatalf("Close = %v, want nil for administrative close", err)
	}
	select {
	case <-dialExited:
	default:
		t.Fatal("Close returned before dial worker exited")
	}
	if _, err := local.Write([]byte("x")); err == nil {
		t.Fatal("flow local connection was not closed")
	}
}

func TestFlowWorkerPanicIsReturned(t *testing.T) {
	defer goleak.VerifyNone(t)
	local, peer := net.Pipe()
	defer peer.Close()
	router := routerFunc(func(context.Context, string) (bool, error) { panic("route boom") })
	flow := newFlowActor(context.Background(), local, router, nil, nil, ProtoTCP, testEndpointID(), nil)
	err := flow.Wait()
	if err == nil || !strings.Contains(err.Error(), "route boom") {
		t.Fatalf("Wait = %v, want panic", err)
	}
}

// joinProbeConn makes the local-reader worker's final remote.Close observable
// and keeps that worker alive until the test releases it. Its read side wakes
// as soon as closing starts, allowing serveUDPConn's parent loop to finish.
type joinProbeConn struct {
	closed             chan struct{}
	firstCloseStarted  chan struct{}
	releaseFirstClose  chan struct{}
	firstCloseReturned chan struct{}
	firstClose         atomic.Bool
}

func newJoinProbeConn() *joinProbeConn {
	return &joinProbeConn{
		closed:             make(chan struct{}),
		firstCloseStarted:  make(chan struct{}),
		releaseFirstClose:  make(chan struct{}),
		firstCloseReturned: make(chan struct{}),
	}
}

func (c *joinProbeConn) Read([]byte) (int, error) {
	<-c.closed
	return 0, net.ErrClosed
}

func (c *joinProbeConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *joinProbeConn) Close() error {
	if c.firstClose.CompareAndSwap(false, true) {
		close(c.firstCloseStarted)
		close(c.closed)
		<-c.releaseFirstClose
		close(c.firstCloseReturned)
	}
	return nil
}

func (c *joinProbeConn) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (c *joinProbeConn) RemoteAddr() net.Addr             { return &net.UDPAddr{} }
func (c *joinProbeConn) SetDeadline(time.Time) error      { return nil }
func (c *joinProbeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *joinProbeConn) SetWriteDeadline(time.Time) error { return nil }

func TestServeUDPConnJoinsLocalReader(t *testing.T) {
	defer goleak.VerifyNone(t)
	s := newUDPTestStack(t)
	// Destroy must run before the deferred leak check, not as a later t.Cleanup.
	defer s.Destroy()
	local, err := gonet.DialUDP(s,
		&tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.1").To4())},
		&tcpip.FullAddress{Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.9").To4()), Port: 53},
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	remote := newJoinProbeConn()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(remote.releaseFirstClose) }) }
	defer release()

	done := make(chan struct{})
	go func() {
		serveUDPConn(local, remote, nil)
		close(done)
	}()
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-remote.firstCloseStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("local reader did not exit and close the remote connection")
	}
	select {
	case <-done:
		t.Fatal("serveUDPConn returned before its local reader exited")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("serveUDPConn did not return after its local reader exited")
	}
	select {
	case <-remote.firstCloseReturned:
	default:
		t.Fatal("serveUDPConn returned before the local reader's Close call finished")
	}
}
