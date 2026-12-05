package netstack

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime/debug"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

const udpIdleTimeoutDefault = 60 * time.Second

// udpIdleTimeout is a variable so tests can exercise idle reaping quickly.
var udpIdleTimeout = udpIdleTimeoutDefault

// idleConn resets a read deadline before every read and write. Once neither
// direction has made progress for udpIdleTimeout, the blocked read fails and
// the existing copy-loop close propagation tears down the whole UDP flow.
type idleConn struct {
	net.Conn
	timeout time.Duration
}

func newIdleConn(conn net.Conn) *idleConn {
	// A flow's timeout is immutable. Apart from making the setting consistent
	// across both copy loops, this lets tests restore the override without
	// racing goroutines that are still unwinding their previous flow.
	return &idleConn{Conn: conn, timeout: udpIdleTimeout}
}

func (c *idleConn) arm() {
	_ = c.SetReadDeadline(time.Now().Add(c.timeout))
}

func (c *idleConn) Read(b []byte) (int, error) {
	c.arm()
	n, err := c.Conn.Read(b)
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		return 0, fmt.Errorf("udp flow idle for %s: %w", c.timeout, err)
	}
	return n, err
}

func (c *idleConn) Write(b []byte) (int, error) {
	c.arm()
	return c.Conn.Write(b)
}

var flowBufPool = sync.Pool{New: func() any {
	b := make([]byte, 64*1024)
	return &b
}}

// Router decides per flow whether to dial directly or via the tunnel.
type Router interface {
	Route(ctx context.Context, target string) (direct bool, err error)
}

// TunnelDialer returns a fresh tunnel stream (yamux stream) ready for
// WriteProxyInfo.
type TunnelDialer func(ctx context.Context) (net.Conn, error)

// DirectDialer dials a flow target locally (PAC DIRECT path). nil means
// default direct dialing with a net.Dialer using dialTimeout and DialContext.
// The engine injects a VPN-protecting dialer on Android so direct flows bypass
// the VPN.
//
// For "udp" dials the returned conn MUST be a *net.UDPConn: the direct UDP
// path (serveUDPConn) uses the type to pick native, unframed datagram
// semantics — a wrapped conn would silently get the tunnel's length-prefix
// stream framing instead.
type DirectDialer func(ctx context.Context, network, addr string) (net.Conn, error)

// defaultDirectDial is the DirectDialer used when dd is nil. DialContext
// honors flow cancellation while Timeout retains the existing dial bound.
func defaultDirectDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, network, addr)
}

// TCPForwarder returns the gVisor TCP transport handler for stack st.
func (s *FlowSupervisor) TCPForwarder(st *stack.Stack) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return tcp.NewForwarder(st, 0, 100000, func(request *tcp.ForwarderRequest) {
		defer request.Complete(false)
		id := request.ID()
		w := &waiter.Queue{}
		endpoint, tcpErr := request.CreateEndpoint(w)
		if tcpErr != nil {
			log.Debugf("[TUN-TCP] create endpoint: %v", tcpErr)
			return
		}
		local := gonet.NewTCPConn(w, endpoint)
		if err := s.start(local, ProtoTCP, id); err != nil {
			log.Debugf("[TUN-TCP] start %s: %v", Target(id), err)
		}
	}).HandlePacket
}

// UDPForwarder returns the gVisor UDP transport handler. CreateEndpoint stays
// synchronous; only dialing and relaying move into a supervised flow actor.
func (s *FlowSupervisor) UDPForwarder(st *stack.Stack) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return udp.NewForwarder(st, func(request *udp.ForwarderRequest) bool {
		id := request.ID()
		w := &waiter.Queue{}
		endpoint, udpErr := request.CreateEndpoint(w)
		if udpErr != nil {
			log.Debugf("[TUN-UDP] create endpoint: %v", udpErr)
			return false
		}
		local := gonet.NewUDPConn(w, endpoint)
		if err := s.start(local, ProtoUDP, id); err != nil {
			log.Debugf("[TUN-UDP] start %s: %v", Target(id), err)
			return false
		}
		return true
	}).HandlePacket
}

// TCPForwarder returns the gVisor TCP transport handler for stack s. A nil
// dd keeps the default local DialContext dialing with dialTimeout.
//
// Deprecated: use NewFlowSupervisor and its TCPForwarder method.
func TCPForwarder(s *stack.Stack, r Router, d TunnelDialer, dd DirectDialer) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return tcp.NewForwarder(s, 0, 100000, func(request *tcp.ForwarderRequest) {
		defer request.Complete(false)
		id := request.ID()
		target := Target(id)

		w := &waiter.Queue{}
		endpoint, terr := request.CreateEndpoint(w)
		if terr != nil {
			log.Debugf("[TUN-TCP] create endpoint: %v", terr)
			return
		}
		conn := gonet.NewTCPConn(w, endpoint)
		// gVisor forwarder callbacks have no context; dialRemote passes this
		// background context through to the tunnel dialer unchanged.
		remote, err := dialRemote(context.Background(), "tcp", r, d, dd, ProtoTCP, id)
		if err != nil {
			log.Debugf("[TUN-TCP] dial %s: %v", target, err)
			_ = conn.Close()
			return
		}
		if err := pipe(conn, remote); err != nil {
			log.Debugf("[TUN-TCP] relay %s: %v", target, err)
		}
	}).HandlePacket
}

// UDPForwarder returns the gVisor UDP transport handler. onAnswer is called
// for every datagram returning from the remote side (used to sniff DNS
// answers and pin routes). A nil dd keeps the default local DialContext
// dialing with dialTimeout.
//
// Deprecated: use NewFlowSupervisor and its UDPForwarder method.
func UDPForwarder(s *stack.Stack, r Router, d TunnelDialer, dd DirectDialer, onAnswer func(data []byte)) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return udp.NewForwarder(s, func(request *udp.ForwarderRequest) bool {
		// gVisor's udp.Forwarder invokes this handler SYNCHRONOUSLY on the
		// TUN->dispatcher goroutine (unlike tcp.NewForwarder, which runs its
		// handler in a dedicated goroutine), so a blocking dialRemote below
		// (yamux SYN semaphore, slow stream write) would stall delivery of
		// ALL packets, including TCP. CreateEndpoint is non-blocking, so it
		// runs inline (its failure is reported as "unhandled" and the stack
		// may answer with ICMP port unreachable), and only the dialing and
		// relaying run on their own goroutine. The endpoint, waiter queue and
		// id are per-request values, safe to use asynchronously.
		id := request.ID()
		w := &waiter.Queue{}
		endpoint, terr := request.CreateEndpoint(w)
		if terr != nil {
			log.Debugf("[TUN-UDP] create endpoint: %v", terr)
			return false
		}
		conn := gonet.NewUDPConn(w, endpoint)
		go func() {
			// gVisor forwarder callbacks have no context; dialRemote passes this
			// background context through to the tunnel dialer unchanged.
			remote, err := dialRemote(context.Background(), "udp", r, d, dd, ProtoUDP, id)
			if err != nil {
				log.Debugf("[TUN-UDP] dial %s: %v", Target(id), err)
				_ = conn.Close()
				return
			}
			if err := serveUDPConn(conn, remote, onAnswer); err != nil {
				log.Debugf("[TUN-UDP] relay %s: %v", Target(id), err)
			}
		}()
		return true
	}).HandlePacket
}

// dialRemote consults the router, then dials either locally (direct) or via
// the tunnel (writing the stream header). A nil dd falls back to
// defaultDirectDial.
func dialRemote(ctx context.Context, network string, r Router, d TunnelDialer, dd DirectDialer, proto byte, id stack.TransportEndpointID) (net.Conn, error) {
	direct, err := r.Route(ctx, Target(id))
	if err != nil {
		log.Warnf("route %s: %v, tunneling", Target(id), err)
		direct = false
	}
	if direct {
		if dd == nil {
			dd = defaultDirectDial
		}
		return dd(ctx, network, Target(id))
	}
	remote, err := d(ctx)
	if err != nil {
		return nil, err
	}
	if err := WriteProxyInfo(remote, proto, id); err != nil {
		_ = remote.Close()
		return nil, err
	}
	return remote, nil
}

// serveUDPConn pipes a gVisor UDP endpoint against a remote conn. Direct
// connections pass datagrams natively; tunnel connections use framing.
func serveUDPConn(conn *gonet.UDPConn, remote net.Conn, onAnswer func([]byte)) (result error) {
	packetConn := isPacketConn(remote)
	remote = newIdleConn(remote)
	var workers sync.WaitGroup
	var localReaderErr error
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer func() {
			if value := recover(); value != nil {
				localReaderErr = &lifecycle.PanicError{Worker: "udp-local-reader", Value: value, Stack: debug.Stack()}
			}
		}()
		defer remote.Close()
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		buf := (*bufp)[:]
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			var writeErr error
			if packetConn {
				_, writeErr = remote.Write(buf[:n])
			} else {
				writeErr = WriteDatagram(remote, buf[:n])
			}
			if writeErr != nil {
				return
			}
		}
	}()
	defer func() {
		_ = conn.Close()
		_ = remote.Close()
		workers.Wait()
		result = errors.Join(result, localReaderErr)
	}()

	var buf []byte
	if packetConn {
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		buf = (*bufp)[:]
	}
	for {
		var data []byte
		if packetConn {
			n, err := remote.Read(buf)
			if err != nil {
				return
			}
			data = buf[:n]
		} else {
			decoded, err := ReadDatagram(remote)
			if err != nil {
				return
			}
			data = decoded
		}
		if onAnswer != nil {
			onAnswer(data)
		}
		if _, err := conn.Write(data); err != nil {
			return
		}
	}
}

// isPacketConn reports whether c is a native packet conn (UDP, unframed).
func isPacketConn(c net.Conn) bool {
	_, ok := c.(*net.UDPConn)
	return ok
}
