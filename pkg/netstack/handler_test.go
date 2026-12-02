package netstack

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

func testID(ip string, port uint16) stack.TransportEndpointID {
	return stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP(ip).To4()),
		LocalPort:     port,
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4()),
		RemotePort:    9999,
	}
}

func TestHandleTCPStreamProxiesRequest(t *testing.T) {
	// fake target: echoes received bytes
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		c, _ := target.Accept()
		if c != nil {
			buf := make([]byte, 64)
			n, _ := c.Read(buf)
			_, _ = c.Write(buf[:n])
			c.Close()
		}
	}()
	targetAddr := target.Addr().(*net.TCPAddr)

	a, b := net.Pipe()
	id := testID("127.0.0.1", uint16(targetAddr.Port))
	go HandleTCPStream(b, id)

	// client side of pipe acts as the tunnel stream
	// (HandleTCPStream does NOT read the header itself; write payload directly)
	_, _ = a.Write([]byte("echo me"))
	_ = a.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, err := a.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "echo me" {
		t.Errorf("got %q", buf[:n])
	}
}

func TestHandleUDPStreamProxiesDatagrams(t *testing.T) {
	// fake UDP target: echoes datagrams
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		buf := make([]byte, MaxDatagram)
		for {
			n, addr, err := target.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = target.WriteTo(buf[:n], addr)
		}
	}()
	targetAddr := target.LocalAddr().(*net.UDPAddr)

	a, b := net.Pipe()
	id := testID("127.0.0.1", uint16(targetAddr.Port))
	go HandleUDPStream(b, id)

	_ = WriteDatagram(a, []byte("udp echo"))
	_ = a.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := ReadDatagram(bufio.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "udp echo" {
		t.Errorf("got %q", got)
	}
	// unblock/terminate the handler goroutine: closing the stream side must
	// tear the flow down (stream->udp reader errors, UDP socket closed)
	_ = a.Close()
}

func TestHandleUDPStreamTerminatesWhenStreamCloses(t *testing.T) {
	// fake UDP target that never responds (idle flow)
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	targetAddr := target.LocalAddr().(*net.UDPAddr)

	a, b := net.Pipe()
	id := testID("127.0.0.1", uint16(targetAddr.Port))
	done := make(chan struct{})
	go func() {
		HandleUDPStream(b, id)
		close(done)
	}()

	// client closes the tunnel stream while the UDP target is idle
	_ = a.Close()

	select {
	case <-done:
		// handler returned: goroutine and UDP socket released
	case <-time.After(3 * time.Second):
		t.Fatal("HandleUDPStream did not return after stream close (goroutine/socket leak)")
	}
}

func TestHandleTCPStreamDeliversResponseAfterHalfClose(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	const request = "request followed by FIN"
	const response = "response after client half-close"
	targetDone := make(chan error, 1)
	go func() {
		conn, err := target.Accept()
		if err != nil {
			targetDone <- err
			return
		}
		defer conn.Close()
		got, err := io.ReadAll(conn)
		if err != nil {
			targetDone <- fmt.Errorf("read request through EOF: %w", err)
			return
		}
		if string(got) != request {
			targetDone <- fmt.Errorf("request = %q, want %q", got, request)
			return
		}
		if _, err := conn.Write([]byte(response)); err != nil {
			targetDone <- fmt.Errorf("write response: %w", err)
			return
		}
		targetDone <- nil
	}()

	clientTransport, serverTransport := net.Pipe()
	clientSession, err := yamux.Client(clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()
	serverSession, err := yamux.Server(serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	clientStream, err := clientSession.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	serverStream, err := serverSession.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	targetAddr := target.Addr().(*net.TCPAddr)
	id := testID("127.0.0.1", uint16(targetAddr.Port))
	handlerDone := make(chan struct{})
	go func() {
		HandleTCPStream(serverStream, id)
		close(handlerDone)
	}()

	if _, err := clientStream.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	// yamux Close sends a FIN and prohibits further local writes, but reads
	// remain available until the peer's FIN. It therefore acts as CloseWrite.
	if err := clientStream.Close(); err != nil {
		t.Fatal(err)
	}
	_ = clientStream.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(clientStream)
	if err != nil {
		t.Fatalf("read response after half-close: %v", err)
	}
	if string(got) != response {
		t.Fatalf("response after half-close = %q, want %q", got, response)
	}
	select {
	case err := <-targetDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("EOF-delimited target did not finish")
	}
	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("TCP handler did not finish after both sides closed")
	}
}

func TestHandleTCPStreamUnreachableTargetClosesStream(t *testing.T) {
	// grab a port that is (almost certainly) unbound
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	l.Close()

	a, b := net.Pipe()
	go HandleStream(b) // reads header, dial fails, must close the stream

	_ = WriteProxyInfo(a, ProtoTCP, testID("127.0.0.1", port))
	_ = a.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := a.Read(make([]byte, 1)); err == nil {
		t.Error("expected stream close after unreachable TCP target")
	}
	_ = a.Close()
}

func TestHandleStreamDispatches(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		c, _ := target.Accept()
		if c != nil {
			buf := make([]byte, 64)
			n, _ := c.Read(buf)
			_, _ = c.Write(buf[:n])
			c.Close()
		}
	}()
	targetAddr := target.Addr().(*net.TCPAddr)

	a, b := net.Pipe()
	go HandleStream(b) // reads header itself

	id := testID("127.0.0.1", uint16(targetAddr.Port))
	_ = WriteProxyInfo(a, ProtoTCP, id)
	_, _ = a.Write([]byte("dispatched"))
	_ = a.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, err := a.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "dispatched" {
		t.Errorf("got %q", buf[:n])
	}
}

func TestHandleStreamUnknownProtoClosesStream(t *testing.T) {
	a, b := net.Pipe()
	go HandleStream(b)
	var buf bytes.Buffer
	_ = WriteProxyInfo(&buf, ProtoTCP, testID("127.0.0.1", 80))
	data := buf.Bytes()
	data[0] = 0x07 // unknown protocol byte (proto is the first header byte)
	_ = a.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = a.Write(data)
	// HandleStream must close the stream after rejecting the header
	_ = a.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := a.Read(make([]byte, 1)); err == nil {
		t.Error("expected stream close after unknown proto")
	}
	_ = a.Close()
}
