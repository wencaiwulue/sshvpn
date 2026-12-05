package netstack

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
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
	handlerDone := make(chan struct{})
	go func() {
		HandleTCPStream(b, id)
		close(handlerDone)
	}()
	t.Cleanup(func() {
		_ = a.Close()
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Error("TCP handler did not exit after the test stream closed")
		}
	})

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

func TestHandleUDPStreamJoinsStreamReaderWhenRemoteFails(t *testing.T) {
	stream, streamPeer := net.Pipe()
	defer streamPeer.Close()
	trackedStream := newCloseTrackingConn(stream)
	reader := &readTrackingConn{Conn: trackedStream, readReturned: make(chan struct{}, 1)}
	remote, remotePeer := net.Pipe()
	defer remotePeer.Close()
	failingRemote := &readErrorConn{Conn: remote, err: errors.New("remote read failed")}

	done := make(chan struct{})
	go func() {
		handleUDPStream(reader, failingRemote)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handleUDPStream did not return after the remote read failed")
	}
	select {
	case <-trackedStream.closed:
	default:
		t.Fatal("handleUDPStream returned without closing the stream")
	}
	select {
	case <-reader.readReturned:
	default:
		t.Fatal("handleUDPStream returned before its stream reader exited")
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

func TestPipeYamuxPreservesDelayedResponseAfterLocalEOF(t *testing.T) {
	clientTransport, serverTransport := net.Pipe()
	clientConfig := yamux.DefaultConfig()
	// Production disables yamux's destructive close-wait: local Close sends FIN
	// but must not reset a stream whose delayed response is still readable.
	clientConfig.StreamCloseTimeout = 0
	clientSession, err := yamux.Client(clientTransport, clientConfig)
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

	app, appPeer := tcpConnPair(t)
	defer app.Close()
	const request = "request followed by EOF"
	const response = "slow response preserved intact"
	peerDone := make(chan error, 1)
	go func() {
		got := make([]byte, len(request))
		if _, err := io.ReadFull(serverStream, got); err != nil {
			peerDone <- err
			return
		}
		if string(got) != request {
			peerDone <- fmt.Errorf("request = %q, want %q", got, request)
			return
		}
		time.Sleep(200 * time.Millisecond)
		if _, err := serverStream.Write([]byte(response)); err != nil {
			peerDone <- fmt.Errorf("write delayed response: %w", err)
			return
		}
		peerDone <- serverStream.Close()
	}()
	pipeDone := make(chan struct{})
	go func() {
		pipe(appPeer, clientStream)
		close(pipeDone)
	}()

	if _, err := app.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	if err := app.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(app)
	if err != nil {
		t.Fatalf("read delayed response: %v", err)
	}
	if string(got) != response {
		t.Fatalf("delayed response = %q, want %q", got, response)
	}
	if err := <-peerDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-pipeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("pipe did not finish after both directions completed")
	}
}

type readTrackingConn struct {
	net.Conn
	readReturned chan struct{}
}

func (c *readTrackingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		select {
		case c.readReturned <- struct{}{}:
		default:
		}
	}
	return n, err
}

func TestPipeWithoutCloseWriteHungPeerReturnsAfterGraceTimeout(t *testing.T) {
	local, localPeer := net.Pipe()
	defer localPeer.Close()
	reverse, reversePeer := net.Pipe()
	defer reversePeer.Close()
	tracked := &readTrackingConn{Conn: reverse, readReturned: make(chan struct{}, 1)}
	pipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(local, tracked, 50*time.Millisecond)
		close(pipeDone)
	}()
	// net.Pipe cannot propagate a write-side EOF. Finish only local -> reverse;
	// the peer never sends or closes, so the reverse copier remains blocked
	// until the fallback grace teardown.
	_ = localPeer.Close()

	select {
	case <-pipeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("pipe remained stranded after its grace timeout")
	}
	select {
	case <-tracked.readReturned:
	case <-time.After(time.Second):
		t.Fatal("reverse copy goroutine remained blocked in Read")
	}
}

func TestPipeTwoYamuxHopsDeliverEOFAndDelayedResponse(t *testing.T) {
	clientTransport, serverTransport := tcpConnPair(t)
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

	app, appPeer := tcpConnPair(t)
	defer app.Close()
	target, targetPeer := tcpConnPair(t)
	defer target.Close()

	const grace = time.Second
	clientPipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(appPeer, clientStream, grace)
		close(clientPipeDone)
	}()
	serverPipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(serverStream, targetPeer, grace)
		close(serverPipeDone)
	}()

	const request = "request whose body ends at EOF"
	const response = "response after EOF"
	targetDone := make(chan error, 1)
	go func() {
		got, err := io.ReadAll(target)
		if err != nil {
			targetDone <- fmt.Errorf("read request through EOF: %w", err)
			return
		}
		if string(got) != request {
			targetDone <- fmt.Errorf("request = %q, want %q", got, request)
			return
		}
		time.Sleep(50 * time.Millisecond)
		if _, err := target.Write([]byte(response)); err != nil {
			targetDone <- fmt.Errorf("write delayed response: %w", err)
			return
		}
		targetDone <- target.CloseWrite()
	}()

	if _, err := app.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	if err := app.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(app)
	if err != nil {
		t.Fatalf("read response through both proxies: %v", err)
	}
	if string(got) != response {
		select {
		case targetErr := <-targetDone:
			t.Fatalf("response = %q, want %q (target result: %v)", got, response, targetErr)
		case <-time.After(time.Second):
			t.Fatalf("response = %q, want %q (target still waiting for request EOF)", got, response)
		}
	}
	if err := <-targetDone; err != nil {
		t.Fatal(err)
	}
	for name, done := range map[string]<-chan struct{}{
		"client": clientPipeDone,
		"server": serverPipeDone,
	} {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s pipe did not finish after both directions completed", name)
		}
	}
}

func TestPipeDirectTCPDelayedFirstResponseExceedsGrace(t *testing.T) {
	app, appPeer := tcpConnPair(t)
	defer app.Close()
	target, targetPeer := tcpConnPair(t)
	defer target.Close()

	const grace = 50 * time.Millisecond
	pipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(appPeer, targetPeer, grace)
		close(pipeDone)
	}()

	const response = "delayed first response"
	targetDone := make(chan error, 1)
	go func() {
		if _, err := io.ReadAll(target); err != nil {
			targetDone <- err
			return
		}
		// CloseWrite propagated the request EOF successfully. A response that
		// starts after the fallback grace window must still be preserved.
		time.Sleep(4 * grace)
		if _, err := target.Write([]byte(response)); err != nil {
			targetDone <- err
			return
		}
		targetDone <- target.CloseWrite()
	}()

	if _, err := app.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := app.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(app)
	if err != nil {
		t.Fatalf("read delayed first response: %v", err)
	}
	if string(got) != response {
		t.Fatalf("delayed first response = %q, want %q", got, response)
	}
	if err := <-targetDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-pipeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("pipe did not finish after delayed response completed")
	}
}

func TestPipeActiveResponseIsNotLimitedByGraceWindow(t *testing.T) {
	app, appPeer := tcpConnPair(t)
	defer app.Close()
	target, targetPeer := tcpConnPair(t)
	defer target.Close()

	const grace = time.Second
	pipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(appPeer, targetPeer, grace)
		close(pipeDone)
	}()

	response := bytes.Repeat([]byte("active-response-chunk-"), 6)
	targetDone := make(chan error, 1)
	go func() {
		if _, err := io.ReadAll(target); err != nil {
			targetDone <- err
			return
		}
		for offset := 0; offset < len(response); offset += len(response) / 6 {
			time.Sleep(200 * time.Millisecond)
			end := offset + len(response)/6
			if _, err := target.Write(response[offset:end]); err != nil {
				targetDone <- err
				return
			}
		}
		targetDone <- target.CloseWrite()
	}()

	if _, err := app.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := app.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(app)
	if err != nil {
		t.Fatalf("read continuously progressing response: %v", err)
	}
	if !bytes.Equal(got, response) {
		t.Fatalf("active response was truncated: got %d bytes, want %d", len(got), len(response))
	}
	if err := <-targetDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-pipeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("pipe did not finish after active response completed")
	}
}

type closeTrackingConn struct {
	net.Conn
	closeOnce sync.Once
	closed    chan struct{}
}

func newCloseTrackingConn(conn net.Conn) *closeTrackingConn {
	return &closeTrackingConn{Conn: conn, closed: make(chan struct{})}
}

func (c *closeTrackingConn) Close() error {
	err := c.Conn.Close()
	c.closeOnce.Do(func() { close(c.closed) })
	return err
}

type readErrorConn struct {
	net.Conn
	err error
}

func (c *readErrorConn) Read([]byte) (int, error) { return 0, c.err }

func TestPipeCopyErrorClosesBothConnectionsImmediately(t *testing.T) {
	a, aPeer := net.Pipe()
	defer aPeer.Close()
	b, bPeer := net.Pipe()
	defer bPeer.Close()
	trackedA := newCloseTrackingConn(a)
	trackedB := newCloseTrackingConn(b)
	failing := &readErrorConn{Conn: trackedA, err: errors.New("copy failed")}

	pipeDone := make(chan struct{})
	go func() {
		pipeWithGrace(failing, trackedB, 2*time.Second)
		close(pipeDone)
	}()

	select {
	case <-pipeDone:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("pipe waited for grace after a non-EOF copy error")
	}
	for name, closed := range map[string]<-chan struct{}{
		"error source": trackedA.closed,
		"idle peer":    trackedB.closed,
	} {
		select {
		case <-closed:
		default:
			t.Fatalf("%s connection was not closed immediately", name)
		}
	}
}

func tcpConnPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan *net.TCPConn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptTCP()
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- conn
	}()
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case server := <-accepted:
		return client, server
	case err := <-acceptErr:
		_ = client.Close()
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		_ = client.Close()
		t.Fatal("timed out accepting TCP test connection")
	}
	return nil, nil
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
	handlerDone := make(chan struct{})
	go func() {
		HandleStream(b) // reads header itself
		close(handlerDone)
	}()
	t.Cleanup(func() {
		_ = a.Close()
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Error("dispatched handler did not exit after the test stream closed")
		}
	})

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
