package server

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/wencaiwulue/sshvpn/pkg/netstack"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestServeEndToEndTCPFlow(t *testing.T) {
	// upstream echo target
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { defer c.Close(); _, _ = io.Copy(c, c) }(c)
		}
	}()
	targetPort := target.Addr().(*net.TCPAddr).Port

	const listenAddr = "127.0.0.1:45678"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Serve(ctx, listenAddr) }()

	time.Sleep(300 * time.Millisecond)

	conn, err := net.Dial("tcp", listenAddr)
	if err != nil {
		t.Fatalf("dial server: %v", err)
	}
	defer conn.Close()
	session, err := yamux.Client(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	stream, err := session.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()

	id := stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4()),
		LocalPort:     uint16(targetPort),
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4()),
		RemotePort:    12345,
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, id); err != nil {
		t.Fatal(err)
	}
	msg := []byte("round trip through server")
	if _, err := stream.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	_ = stream.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(msg) {
		t.Errorf("got %q, want %q", got, msg)
	}

	// shutdown must not error
	cancel()
	select {
	case err := <-errCh:
		if err != nil && err != context.Canceled {
			t.Errorf("Serve returned %v, want context.Canceled or nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Serve did not return after ctx cancel")
	}
}
