package netstack

import (
	"fmt"
	"net"
	"time"

	"github.com/hashicorp/yamux"
	gossh "golang.org/x/crypto/ssh"
)

// keepAliveInterval detects dead SSH tunnels.
const keepAliveInterval = 15 * time.Second

// DialTunnel dials the sship server's loopback listener through an
// established SSH connection (one direct-tcpip channel) and wraps it in a
// yamux client session.
func DialTunnel(client *gossh.Client, addr string) (*yamux.Session, error) {
	conn, err := client.Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s over ssh: %w", addr, err)
	}
	cfg := yamux.DefaultConfig()
	cfg.KeepAliveInterval = keepAliveInterval
	// Stream.Close is our request-half-close primitive. Its default close-wait
	// would reset a still-readable stream after five minutes and discard a
	// delayed response; the peer's EOF or a transport error ends the drain.
	cfg.StreamCloseTimeout = 0
	session, err := yamux.Client(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("yamux client on %s: %w", addr, err)
	}
	return session, nil
}

// ServeTunnel wraps a server-side accepted TCP connection in a yamux server
// session.
func ServeTunnel(conn net.Conn) (*yamux.Session, error) {
	cfg := yamux.DefaultConfig()
	cfg.KeepAliveInterval = keepAliveInterval
	// Stream.Close is our request-half-close primitive. Its default close-wait
	// would reset a still-readable stream after five minutes and discard a
	// delayed response; the peer's EOF or a transport error ends the drain.
	cfg.StreamCloseTimeout = 0
	session, err := yamux.Server(conn, cfg)
	if err != nil {
		return nil, fmt.Errorf("yamux server: %w", err)
	}
	return session, nil
}
