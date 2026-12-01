package netstack

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// newUDPTestStack builds a minimal gVisor stack with one channel NIC, so a
// real *gonet.UDPConn can be handed to serveUDPConn without a TUN device.
func newUDPTestStack(t *testing.T) *stack.Stack {
	t.Helper()
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{udp.NewProtocol},
	})
	if err := s.CreateNIC(1, channel.New(256, 1500, "")); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}
	addr := tcpip.AddrFromSlice(net.ParseIP("10.0.0.1").To4())
	if err := s.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: addr.WithPrefix(),
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("AddProtocolAddress: %v", err)
	}
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
	})
	return s
}

// TestServeUDPConnDirectFlowTerminatesWhenConnCloses is the regression test
// for the direct-path UDP flow leak: a *net.UDPConn remote has no read
// deadline and its Read only errors once the socket is closed, so when the
// app closes the flow (the gVisor conn dies) the main remote->conn read loop
// must be unblocked by the conn->remote goroutine closing remote on exit —
// otherwise serveUDPConn leaks 2 goroutines + the UDP socket + the gVisor
// endpoint for the process lifetime.
func TestServeUDPConnDirectFlowTerminatesWhenConnCloses(t *testing.T) {
	// Silent UDP target: never responds, so the main read loop stays blocked
	// in remote.Read for as long as the socket is open.
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	remote, err := net.DialTimeout("udp", target.LocalAddr().String(), dialTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := remote.(*net.UDPConn); !ok {
		t.Fatalf("expected *net.UDPConn on the direct path, got %T", remote)
	}

	s := newUDPTestStack(t)
	conn, err := gonet.DialUDP(s,
		&tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.1").To4())},
		&tcpip.FullAddress{Addr: tcpip.AddrFromSlice(net.ParseIP("10.0.0.9").To4()), Port: 53},
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		serveUDPConn(conn, remote, nil)
		close(done)
	}()

	// The app closes the flow while the remote UDP target is idle.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
		// serveUDPConn returned: both goroutines exited and the remote
		// socket (and gVisor endpoint) were released.
	case <-time.After(3 * time.Second):
		t.Fatal("serveUDPConn did not return after gVisor conn close (goroutine/socket leak)")
	}
}

// testStack builds a minimal gVisor stack with one channel NIC and both
// transport protocols, enough for the forwarder constructors to register.
func testStack(t *testing.T) *stack.Stack {
	t.Helper()
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if err := s.CreateNIC(1, channel.New(256, 1500, "")); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}
	return s
}

// testEndpointID describes a flow to 1.2.3.4:80 (Target() format
// "1.2.3.4:80") from 192.168.0.1:54321.
func testEndpointID() stack.TransportEndpointID {
	return stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP("1.2.3.4").To4()),
		LocalPort:     80,
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("192.168.0.1").To4()),
		RemotePort:    54321,
	}
}

// staticRouter routes every flow to direct (or tunnel when direct is false),
// never erroring.
type staticRouter struct{ direct bool }

func (r staticRouter) Route(string) (bool, error) { return r.direct, nil }

// TestForwarderDirectFlowUsesInjectedDirectDialer pins the wiring at the unit
// that chooses the dialer: dialRemote with a direct router must call the
// injected DirectDialer, never net.DialTimeout, and the TCP/UDP forwarders
// must accept it without panicking.
func TestForwarderDirectFlowUsesInjectedDirectDialer(t *testing.T) {
	// direct router sends every flow to the direct dialer
	r := staticRouter{direct: true}
	var dialed []string
	dd := DirectDialer(func(network, addr string) (net.Conn, error) {
		dialed = append(dialed, network+"|"+addr)
		return nil, errors.New("no dial")
	})
	s := testStack(t)
	h := TCPForwarder(s, r, nil, dd)
	if h == nil {
		t.Fatal("nil TCP handler")
	}
	hu := UDPForwarder(s, r, nil, dd, nil)
	if hu == nil {
		t.Fatal("nil UDP handler")
	}

	conn, err := dialRemote(context.Background(), "tcp", r, nil, dd, ProtoTCP, testEndpointID())
	if err == nil || conn != nil {
		t.Fatalf("expected error from injected dialer, got %v", conn)
	}
	if len(dialed) != 1 || dialed[0] != "tcp|1.2.3.4:80" {
		t.Fatalf("injected dialer saw %v", dialed)
	}
}

// TestForwarderNilDirectDialerIsDefault verifies the nil DirectDialer keeps
// today's behavior: the direct branch falls back to defaultDirectDial (a
// net.DialTimeout wrapper) instead of a nil-func panic. UDP "connect" is
// local-only, so dialing 127.0.0.1 succeeds instantly and deterministically.
func TestForwarderNilDirectDialerIsDefault(t *testing.T) {
	r := staticRouter{direct: true}
	id := testEndpointID()
	id.LocalAddress = tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4())
	id.LocalPort = 9
	conn, err := dialRemote(context.Background(), "udp", r, nil, nil, ProtoUDP, id)
	if err != nil {
		t.Fatalf("default direct dial: %v", err)
	}
	if _, ok := conn.(*net.UDPConn); !ok {
		t.Fatalf("expected *net.UDPConn from defaultDirectDial, got %T", conn)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}
