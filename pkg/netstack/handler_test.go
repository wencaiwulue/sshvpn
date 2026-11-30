package netstack

import (
	"bufio"
	"bytes"
	"net"
	"testing"
	"time"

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
