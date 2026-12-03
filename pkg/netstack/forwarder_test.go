package netstack

import (
	"net"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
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
