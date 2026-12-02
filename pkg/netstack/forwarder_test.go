package netstack

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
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

func TestDialRemotePassesContextToTunnelDialer(t *testing.T) {
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "flow-context")
	var got context.Context
	dialer := TunnelDialer(func(ctx context.Context) (net.Conn, error) {
		got = ctx
		return nil, errors.New("stop after recording context")
	})

	conn, err := dialRemote(ctx, "tcp", staticRouter{direct: false}, dialer, nil, ProtoTCP, testEndpointID())
	if err == nil || conn != nil {
		t.Fatalf("expected recording dialer error, got conn=%v err=%v", conn, err)
	}
	if got == nil {
		t.Fatal("tunnel dialer was not called")
	}
	if value := got.Value(contextKey{}); value != "flow-context" {
		t.Fatalf("tunnel dialer context value = %v, want flow-context", value)
	}
}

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

// TestTCPForwarderFlowThreadsDirectDialerThroughStack is the Task 4 review
// F2 regression test: beyond the dialRemote unit, a REAL TCP flow entering a
// gvisor stack (SYN injected into a channel NIC, mirroring how the client's
// TUN delivers packets) must reach the injected DirectDialer — proving
// TCPForwarder threads dd into dialRemote for direct-routed targets. The
// handshake is completed by a mini TCP peer reading the stack's SYN-ACK off
// the channel and answering with the final ACK; only then does the forwarder
// handler run dialRemote. The dd refuses the dial, so no remote conn is
// needed and the flow is simply aborted.
func TestTCPForwarderFlowThreadsDirectDialerThroughStack(t *testing.T) {
	// a stack configured like the client's: promiscuous + spoofing NIC so
	// packets to non-local destinations reach the transport layer, where
	// the forwarder handler is registered.
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
		HandleLocal:        false,
	})
	ch := channel.New(256, 1500, "")
	if err := s.CreateNIC(1, ch); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}
	s.SetPromiscuousMode(1, true)
	s.SetSpoofing(1, true)
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})

	called := make(chan string, 1)
	dd := DirectDialer(func(network, addr string) (net.Conn, error) {
		select {
		case called <- network + "|" + addr:
		default:
		}
		return nil, errors.New("refused: recording dialer")
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, TCPForwarder(s, staticRouter{direct: true}, nil, dd))

	// mini TCP peer: 192.168.0.1:54321 -> 1.2.3.4:80. Segments are the same
	// shape the TUN link endpoint injects (raw IP packet in a
	// stack.PacketBuffer).
	src := tcpip.AddrFromSlice(net.ParseIP("192.168.0.1").To4())
	dst := tcpip.AddrFromSlice(net.ParseIP("1.2.3.4").To4())
	sendSegment := func(flags header.TCPFlags, seq, ack uint32) {
		buf := make([]byte, header.IPv4MinimumSize+header.TCPMinimumSize)
		ip := header.IPv4(buf)
		ip.Encode(&header.IPv4Fields{
			TTL:         64,
			Protocol:    uint8(tcp.ProtocolNumber),
			TotalLength: uint16(len(buf)),
			SrcAddr:     src,
			DstAddr:     dst,
		})
		ip.SetChecksum(^ip.CalculateChecksum())
		tcpHdr := header.TCP(buf[header.IPv4MinimumSize:])
		tcpHdr.Encode(&header.TCPFields{
			SrcPort:    54321,
			DstPort:    80,
			SeqNum:     seq,
			AckNum:     ack,
			DataOffset: header.TCPMinimumSize,
			Flags:      flags,
			WindowSize: 65535,
		})
		xsum := header.PseudoHeaderChecksum(tcp.ProtocolNumber, src, dst, header.TCPMinimumSize)
		tcpHdr.SetChecksum(^tcpHdr.CalculateChecksum(xsum))
		ch.InjectInbound(header.IPv4ProtocolNumber, stack.NewPacketBuffer(
			stack.PacketBufferOptions{Payload: buffer.MakeWithData(buf)}))
	}

	// SYN: the stack's forwarder creates the endpoint (SYN-ACK out) and its
	// handler blocks in the handshake until the final ACK arrives.
	sendSegment(header.TCPFlagSyn, 100, 0)

	var synAckPkt *stack.PacketBuffer
	deadline := time.Now().Add(5 * time.Second)
	for synAckPkt == nil && time.Now().Before(deadline) {
		synAckPkt = ch.Read()
		if synAckPkt == nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if synAckPkt == nil {
		t.Fatal("stack never answered the SYN")
	}
	synAck := header.TCP(synAckPkt.ToView().AsSlice()[header.IPv4MinimumSize:])
	if !synAck.Flags().Contains(header.TCPFlagSyn) || !synAck.Flags().Contains(header.TCPFlagAck) {
		t.Fatalf("expected SYN-ACK, flags=%b", synAck.Flags())
	}
	// final ACK: completes the 3-way handshake, unblocking the forwarder
	// handler which then dials via the injected DirectDialer.
	sendSegment(header.TCPFlagAck, synAck.AckNumber(), synAck.SequenceNumber()+1)

	select {
	case got := <-called:
		if want := "tcp|1.2.3.4:80"; got != want {
			t.Fatalf("injected direct dialer saw %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("TCP flow through the stack never reached the injected DirectDialer")
	}
}
