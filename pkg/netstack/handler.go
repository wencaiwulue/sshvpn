package netstack

import (
	"io"
	"net"
	"time"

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

// pipe copies both directions until either side errors, then closes both.
func pipe(a, b net.Conn) {
	errChan := make(chan error, 2)
	go func() {
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		_, err := io.CopyBuffer(b, a, (*bufp)[:])
		errChan <- err
	}()
	go func() {
		bufp := flowBufPool.Get().(*[]byte)
		defer flowBufPool.Put(bufp)
		_, err := io.CopyBuffer(a, b, (*bufp)[:])
		errChan <- err
	}()
	<-errChan
	_ = a.Close()
	_ = b.Close()
	<-errChan
}
