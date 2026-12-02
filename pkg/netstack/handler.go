package netstack

import (
	"io"
	"net"
	"time"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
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
	pipe(stream, remote)
}

// HandleUDPStream dials the UDP target and pipes datagrams (framed on the
// stream side, native datagrams on the UDP side).
func HandleUDPStream(stream net.Conn, id stack.TransportEndpointID) {
	remote, err := net.DialUDP("udp", nil, &net.UDPAddr{
		IP:   id.LocalAddress.AsSlice(),
		Port: int(id.LocalPort),
	})
	if err != nil {
		log.Debugf("[SRV-UDP] dial %s: %v", Target(id), err)
		return
	}
	defer remote.Close()

	// stream -> udp (framed)
	go func() {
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
			if len(data) > 0 {
				if _, err := remote.Write(data); err != nil {
					return
				}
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

// pipe copies both directions, preserving TCP half-close semantics. A clean
// EOF shuts down only the peer's write side and lets the reverse response
// drain. Connections without CloseWrite (including yamux) stay open until both
// copies finish, with a bounded grace period for a peer that never closes.
func pipe(a, b net.Conn) {
	pipeWithGrace(a, b, halfCloseGraceTimeout)
}

func pipeWithGrace(a, b net.Conn, grace time.Duration) {
	errChan := make(chan error, 2)
	copyConn := func(dst, src net.Conn) {
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		// Hide WriterTo and ReaderFrom so TCP fast paths cannot bypass bufp and
		// allocate their own buffers while the pooled one remains checked out.
		_, err := io.CopyBuffer(struct{ io.Writer }{dst}, struct{ io.Reader }{src}, (*bufp)[:])
		if err == nil {
			closeWrite(dst)
		}
		errChan <- err
	}
	go copyConn(b, a)
	go copyConn(a, b)

	firstErr := <-errChan
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-errChan:
		// Both directions completed; full teardown cannot discard a response.
	case <-timer.C:
		log.Warnf("[TCP] reverse copy exceeded %s after first copy finished (first error: %v); closing both connections", grace, firstErr)
		// yamux's first local Close leaves reads blocked. An immediate deadline
		// is required to release that goroutine promptly instead of retaining it
		// for yamux's five-minute StreamCloseTimeout. Deadlines also unblock a
		// stalled writer; Close remains the fallback for other net.Conn types.
		now := time.Now()
		_ = a.SetDeadline(now)
		_ = b.SetDeadline(now)
		_ = a.Close()
		_ = b.Close()
		<-errChan
		return
	}
	_ = a.Close()
	_ = b.Close()
}

// closeWrite propagates EOF without preventing the reverse direction from
// reading. Both *net.TCPConn and *gonet.TCPConn implement CloseWrite.
func closeWrite(c net.Conn) {
	if c, ok := c.(interface{ CloseWrite() error }); ok {
		_ = c.CloseWrite()
		return
	}
	if _, ok := c.(*yamux.Stream); ok {
		// yamux has no CloseWrite. Stream.Close is only a local half-close and
		// starts StreamCloseTimeout (five minutes by default), after which the
		// stream is reset and a delayed response is lost. Keep it open until
		// both copies finish; the peer's own Close supplies the reverse EOF.
		return
	}
	// Other net.Conn implementations have no portable half-close API. Leave
	// them open until the reverse copy completes or pipe's grace timer fires.
}
