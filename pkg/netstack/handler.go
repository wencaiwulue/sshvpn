package netstack

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

const dialTimeout = 5 * time.Second
const halfCloseGraceTimeout = 30 * time.Second

// HandleStream reads the stream header and dispatches to the TCP/UDP handler.
// Called by the server's yamux accept loop.
func HandleStream(stream net.Conn) {
	defer stream.Close()
	proto, id, err := ReadProxyInfo(stream)
	if err != nil {
		log.Debugf("[SRV] failed to read stream header: %v", err)
		return
	}
	log.Debugf("[SRV] proto=%d local=%s:%d remote=%s:%d",
		proto, id.LocalAddress, id.LocalPort, id.RemoteAddress, id.RemotePort)
	switch proto {
	case ProtoTCP:
		HandleTCPStream(stream, id)
	case ProtoUDP:
		HandleUDPStream(stream, id)
	default:
		log.Warnf("[SRV] unknown protocol byte %#x", proto)
	}
}

// HandleTCPStream dials the flow target and pipes raw bytes both ways.
func HandleTCPStream(stream net.Conn, id stack.TransportEndpointID) {
	remote, err := net.DialTimeout("tcp", Target(id), dialTimeout)
	if err != nil {
		log.Debugf("[SRV-TCP] dial %s: %v", Target(id), err)
		return
	}
	defer remote.Close()
	if err := pipe(stream, remote); err != nil {
		log.Debugf("[SRV-TCP] relay %s: %v", Target(id), err)
	}
}

// HandleUDPStream dials the UDP target and pipes datagrams (framed on the
// stream side, native datagrams on the UDP side).
func HandleUDPStream(stream net.Conn, id stack.TransportEndpointID) {
	udpConn, err := net.DialUDP("udp", nil, &net.UDPAddr{
		IP:   id.LocalAddress.AsSlice(),
		Port: int(id.LocalPort),
	})
	if err != nil {
		log.Debugf("[SRV-UDP] dial %s: %v", Target(id), err)
		return
	}
	handleUDPStream(stream, udpConn)
}

// handleUDPStream relays a framed stream over an already-connected UDP socket.
func handleUDPStream(stream net.Conn, udpConn net.Conn) {
	remote := newIdleConn(udpConn)
	stream = newIdleConn(stream)
	var workers sync.WaitGroup
	defer func() {
		_ = remote.Close()
		_ = stream.Close()
		workers.Wait()
	}()

	// stream -> udp (framed)
	workers.Add(1)
	go func() {
		defer workers.Done()
		// Closing the socket on exit unblocks the remote.Read below when the
		// tunnel stream dies while the UDP target is idle. The function-level
		// deferred Close then double-closes harmlessly (net.UDPConn.Close is
		// safe to call twice; the second call just returns net.ErrClosed).
		defer remote.Close()
		for {
			data, err := ReadDatagram(stream)
			if err != nil {
				return
			}
			// Forward every decoded datagram, including valid zero-length UDP
			// keepalives. Besides preserving datagram semantics, Write rearms the
			// idle wrapper's remote-side deadline for this flow.
			if _, err := remote.Write(data); err != nil {
				return
			}
		}
	}()

	// udp -> stream (framed)
	buf := make([]byte, MaxDatagram)
	for {
		n, err := remote.Read(buf)
		if err != nil {
			return
		}
		if err := WriteDatagram(stream, buf[:n]); err != nil {
			return
		}
	}
}

// pipe copies both directions, preserving half-close semantics. A clean EOF
// shuts down only the destination's write side and lets the reverse response
// drain. If the destination cannot propagate EOF, grace acts as an inactivity
// timeout rather than a response lifetime: every reverse read resets it, so a
// slow response making progress can run indefinitely. Any non-EOF copy error
// tears down both sides immediately.
func pipe(a, b net.Conn) error {
	return pipeWithGrace(a, b, halfCloseGraceTimeout)
}

type copyResult struct {
	direction     int
	err           error
	eofPropagated bool
}

type progressReader struct {
	io.Reader
	progress chan<- struct{}
}

func (r progressReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		select {
		case r.progress <- struct{}{}:
		default:
		}
	}
	return n, err
}

func pipeWithGrace(a, b net.Conn, grace time.Duration) error {
	results := make(chan copyResult, 2)
	progress := [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}
	copyConn := func(direction int, dst, src net.Conn) {
		result := copyResult{direction: direction}
		defer func() {
			if value := recover(); value != nil {
				result.err = errors.Join(result.err, &lifecycle.PanicError{
					Worker: fmt.Sprintf("tcp-copier-%d", direction), Value: value, Stack: debug.Stack(),
				})
				result.eofPropagated = false
			}
			results <- result
		}()
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		// Hide WriterTo and ReaderFrom so TCP fast paths cannot bypass bufp and
		// allocate their own buffers while the pooled one remains checked out.
		reader := progressReader{Reader: struct{ io.Reader }{src}, progress: progress[direction]}
		_, result.err = io.CopyBuffer(struct{ io.Writer }{dst}, reader, (*bufp)[:])
		if result.err == nil {
			result.eofPropagated = closeWrite(dst)
		}
	}
	go copyConn(0, b, a)
	go copyConn(1, a, b)

	first := <-results
	if first.err != nil {
		closeBoth(a, b)
		second := <-results // Reap the other copier after Close unblocks it.
		return errors.Join(first.err, second.err)
	}

	// A successful CloseWrite/yamux Close delivers EOF to the peer, so its
	// response is not subject to the fallback inactivity window. Wait for the
	// peer's own EOF (or an error) rather than imposing an idle-response cap.
	if first.eofPropagated {
		second := <-results
		if second.err != nil {
			closeBoth(a, b)
			return second.err
		}
		_ = a.Close()
		_ = b.Close()
		return nil
	}

	// EOF could not be propagated on the first direction. Guard only the
	// still-running reverse direction; there is deliberately no fixed cap on
	// total response time while reads continue to make progress.
	reverse := 1 - first.direction
	reverseSrc := a
	if reverse == 1 {
		reverseSrc = b
	}
	resetDeadline := func() {
		_ = reverseSrc.SetReadDeadline(time.Now().Add(grace))
	}
	resetDeadline()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		select {
		case second := <-results:
			if second.err != nil {
				closeBoth(a, b)
				return second.err
			}
			_ = a.Close()
			_ = b.Close()
			return nil
		case <-progress[reverse]:
			resetDeadline()
			if !timer.Stop() {
				<-timer.C
			}
			timer.Reset(grace)
		case <-timer.C:
			log.Warnf("[TCP] reverse copy inactive for %s after clean EOF; closing both connections", grace)
			closeBoth(a, b)
			second := <-results
			return second.err
		}
	}
}

// closeBoth is best-effort teardown. In particular, a yamux writer stalled in
// waitForSendErr ignores stream deadlines; ConnectionWriteTimeout governs that
// wait, while the session keepalive handles a truly dead transport. Deadlines
// still promptly release ordinary blocked reads (including yamux reads).
func closeBoth(a, b net.Conn) {
	now := time.Now()
	_ = a.SetDeadline(now)
	_ = b.SetDeadline(now)
	_ = a.Close()
	_ = b.Close()
}

// closeWrite propagates EOF without preventing the reverse direction from
// reading and reports whether propagation succeeded. Both *net.TCPConn and
// *gonet.TCPConn implement CloseWrite.
func closeWrite(c net.Conn) bool {
	if c, ok := c.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite() == nil
	}
	if stream, ok := c.(*yamux.Stream); ok {
		// yamux v0.1.2 Stream.Close sends FIN but explicitly permits subsequent
		// reads. It is therefore the stream's half-close primitive: the peer can
		// observe request EOF while this side continues draining its response.
		return stream.Close() == nil
	}
	// Other net.Conn implementations have no portable half-close API. Leave
	// them open until the reverse copy completes or becomes inactive.
	return false
}
