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
// drain. Copy errors still close both sides to unblock the other goroutine.
func pipe(a, b net.Conn) {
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
	if err := <-errChan; err != nil {
		_ = a.Close()
		_ = b.Close()
	}
	<-errChan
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
	if stream, ok := c.(*yamux.Stream); ok {
		// yamux has no CloseWrite method, but Stream.Close is itself a
		// half-close: it sends FIN, rejects later writes, and continues to
		// permit reads until the peer closes its write side.
		_ = stream.Close()
	}
	// Other net.Conn implementations have no portable half-close API. Leave
	// them open until the reverse copy completes; pipe then fully closes both.
}
