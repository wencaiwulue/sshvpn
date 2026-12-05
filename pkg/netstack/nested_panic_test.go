package netstack

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

type panicReadConn struct {
	panicValue string
	closed     chan struct{}
	closeOnce  sync.Once
}

func newPanicReadConn(value string) *panicReadConn {
	return &panicReadConn{panicValue: value, closed: make(chan struct{})}
}
func (c *panicReadConn) Read([]byte) (int, error) { panic(c.panicValue) }
func (c *panicReadConn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
		return len(p), nil
	}
}
func (c *panicReadConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}
func (c *panicReadConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *panicReadConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *panicReadConn) SetDeadline(time.Time) error      { return nil }
func (c *panicReadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *panicReadConn) SetWriteDeadline(time.Time) error { return nil }

func requireSupervisedNestedPanic(t *testing.T, supervisor *FlowSupervisor, want string) {
	t.Helper()
	select {
	case <-supervisor.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("nested worker panic did not terminate the flow supervisor")
	}
	err := supervisor.Close()
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) || !strings.Contains(err.Error(), want) {
		t.Fatalf("flow supervisor Close = %v, want supervised panic %q", err, want)
	}
}

func TestFlowTCPCopierPanicsAreSupervised(t *testing.T) {
	for _, direction := range []string{"local-to-remote", "remote-to-local"} {
		t.Run(direction, func(t *testing.T) {
			var local net.Conn
			var direct DirectDialer
			panicValue := "tcp copier " + direction
			if direction == "local-to-remote" {
				local = newPanicReadConn(panicValue)
				remote, peer := net.Pipe()
				t.Cleanup(func() { _ = peer.Close() })
				direct = func(context.Context, string, string) (net.Conn, error) { return remote, nil }
			} else {
				var peer net.Conn
				local, peer = net.Pipe()
				t.Cleanup(func() { _ = peer.Close() })
				direct = func(context.Context, string, string) (net.Conn, error) {
					return newPanicReadConn(panicValue), nil
				}
			}
			supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, direct, nil)
			if err := supervisor.start(local, ProtoTCP, testEndpointID()); err != nil {
				t.Fatalf("start flow: %v", err)
			}
			requireSupervisedNestedPanic(t, supervisor, panicValue)
		})
	}
}

type panicOnFirstCloseConn struct {
	net.Conn
	readStarted chan struct{}
	readOnce    sync.Once
	firstClose  atomic.Bool
	panicValue  string
}

func (c *panicOnFirstCloseConn) Read(p []byte) (int, error) {
	c.readOnce.Do(func() { close(c.readStarted) })
	return c.Conn.Read(p)
}
func (c *panicOnFirstCloseConn) Close() error {
	err := c.Conn.Close()
	if c.firstClose.CompareAndSwap(false, true) {
		panic(c.panicValue)
	}
	return err
}

func TestFlowUDPLocalReaderPanicIsSupervised(t *testing.T) {
	s := newUDPTestStack(t)
	defer s.Destroy()
	local, err := gonet.DialUDP(s,
		&tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.1").To4())},
		&tcpip.FullAddress{Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.9").To4()), Port: 53},
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	remote, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	panicValue := "udp local reader boom"
	tracked := &panicOnFirstCloseConn{Conn: remote, readStarted: make(chan struct{}), panicValue: panicValue}
	direct := func(context.Context, string, string) (net.Conn, error) { return tracked, nil }
	supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, direct, nil)
	if err := supervisor.start(local, ProtoUDP, testEndpointID()); err != nil {
		t.Fatalf("start flow: %v", err)
	}
	select {
	case <-tracked.readStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("UDP relay did not start")
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	requireSupervisedNestedPanic(t, supervisor, panicValue)
}
