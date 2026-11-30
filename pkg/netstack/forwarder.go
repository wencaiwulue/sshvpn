package netstack

import (
	"context"
	"net"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// Router decides per flow whether to dial directly or via the tunnel.
type Router interface {
	Route(target string) (direct bool, err error)
}

// TunnelDialer returns a fresh tunnel stream (yamux stream) ready for
// WriteProxyInfo.
type TunnelDialer func(ctx context.Context) (net.Conn, error)

// TCPForwarder returns the gVisor TCP transport handler for stack s.
func TCPForwarder(s *stack.Stack, r Router, d TunnelDialer) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return tcp.NewForwarder(s, 0, 100000, func(request *tcp.ForwarderRequest) {
		defer request.Complete(false)
		id := request.ID()
		target := Target(id)

		w := &waiter.Queue{}
		endpoint, terr := request.CreateEndpoint(w)
		if terr != nil {
			log.Debugf("[TUN-TCP] create endpoint: %v", terr)
			return
		}
		conn := gonet.NewTCPConn(w, endpoint)
		remote, err := dialRemote(context.Background(), "tcp", r, d, ProtoTCP, id)
		if err != nil {
			log.Debugf("[TUN-TCP] dial %s: %v", target, err)
			_ = conn.Close()
			return
		}
		pipe(conn, remote)
	}).HandlePacket
}

// UDPForwarder returns the gVisor UDP transport handler. onAnswer is called
// for every datagram returning from the remote side (used to sniff DNS
// answers and pin routes).
func UDPForwarder(s *stack.Stack, r Router, d TunnelDialer, onAnswer func(data []byte)) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
	return udp.NewForwarder(s, func(request *udp.ForwarderRequest) {
		id := request.ID()
		w := &waiter.Queue{}
		endpoint, terr := request.CreateEndpoint(w)
		if terr != nil {
			log.Debugf("[TUN-UDP] create endpoint: %v", terr)
			return
		}
		conn := gonet.NewUDPConn(s, w, endpoint)
		remote, err := dialRemote(context.Background(), "udp", r, d, ProtoUDP, id)
		if err != nil {
			log.Debugf("[TUN-UDP] dial %s: %v", Target(id), err)
			_ = conn.Close()
			return
		}
		go serveUDPConn(conn, remote, onAnswer)
	}).HandlePacket
}

// dialRemote consults the router, then dials either locally (direct) or via
// the tunnel (writing the stream header).
func dialRemote(ctx context.Context, network string, r Router, d TunnelDialer, proto byte, id stack.TransportEndpointID) (net.Conn, error) {
	direct, err := r.Route(Target(id))
	if err != nil {
		log.Warnf("route %s: %v, tunneling", Target(id), err)
		direct = false
	}
	if direct {
		return net.DialTimeout(network, Target(id), dialTimeout)
	}
	remote, err := d(ctx)
	if err != nil {
		return nil, err
	}
	if err := WriteProxyInfo(remote, proto, id); err != nil {
		_ = remote.Close()
		return nil, err
	}
	return remote, nil
}

// serveUDPConn pipes a gVisor UDP endpoint against a remote conn. Direct
// connections pass datagrams natively; tunnel connections use framing.
func serveUDPConn(conn *gonet.UDPConn, remote net.Conn, onAnswer func([]byte)) {
	defer conn.Close()
	defer remote.Close()
	go func() {
		buf := make([]byte, MaxDatagram)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			var werr error
			if isPacketConn(remote) {
				_, werr = remote.Write(buf[:n])
			} else {
				werr = WriteDatagram(remote, buf[:n])
			}
			if werr != nil {
				return
			}
		}
	}()
	buf := make([]byte, MaxDatagram)
	for {
		var data []byte
		if isPacketConn(remote) {
			n, err := remote.Read(buf)
			if err != nil {
				return
			}
			data = buf[:n]
		} else {
			d, err := ReadDatagram(remote)
			if err != nil {
				return
			}
			data = d
		}
		onAnswer(data)
		if _, err := conn.Write(data); err != nil {
			return
		}
	}
}

// isPacketConn reports whether c is a native packet conn (UDP, unframed).
func isPacketConn(c net.Conn) bool {
	_, ok := c.(*net.UDPConn)
	return ok
}
