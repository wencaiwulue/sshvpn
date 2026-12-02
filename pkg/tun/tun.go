package tun

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/wencaiwulue/sship/pkg/config"
)

// Config is the config for TUN device.
type Config struct {
	Name    string
	Addr    string
	Addr6   string
	MTU     int
	Routes  []Route
	Gateway string
}

type tunListener struct {
	addr   net.Addr
	conns  chan net.Conn
	closed chan struct{}
	config Config
}

// Listener TunListener creates a listener for tun tunnel.
func Listener(config Config) (net.Listener, error) {
	ln := &tunListener{
		conns:  make(chan net.Conn, 1),
		closed: make(chan struct{}),
		config: config,
	}

	conn, ifce, err := createTun(config)
	if err != nil {
		log.Errorf("create tun device error: %v", err)
		return nil, err
	}
	addrs, _ := ifce.Addrs()
	log.Debugf("[tun] %s: name: %s, mtu: %d, addrs: %s", conn.LocalAddr(), ifce.Name, ifce.MTU, addrs)

	ln.addr = conn.LocalAddr()
	ln.conns <- conn
	return ln, nil
}

func (l *tunListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
	}

	return nil, errors.New("accept on closed listener")
}

func (l *tunListener) Addr() net.Addr {
	return l.addr
}

func (l *tunListener) Close() error {
	select {
	case <-l.closed:
		return errors.New("listener has been closed")
	default:
		close(l.closed)
	}
	return nil
}

type tunConn struct {
	ifce tun.Device
	// mtu is retained for directly constructed legacy/test connections. Live
	// connections use mtuState, shared with tunEndpoint so SetMTU cannot desync
	// the packet-size check from gVisor's link MTU.
	mtu      int
	mtuState *atomic.Uint32
	addr     net.Addr
	addr6    net.Addr
}

const defaultTunMTU = 1500

func normalizeMTU(mtu int) int {
	if mtu <= 0 {
		return defaultTunMTU
	}
	return mtu
}

func newTunConn(ifce tun.Device, mtu int, addr, addr6 net.Addr) *tunConn {
	mtu = normalizeMTU(mtu)
	state := new(atomic.Uint32)
	state.Store(uint32(mtu))
	return &tunConn{ifce: ifce, mtu: mtu, mtuState: state, addr: addr, addr6: addr6}
}

func (c *tunConn) currentMTU() int {
	if c.mtuState != nil {
		return int(c.mtuState.Load())
	}
	return normalizeMTU(c.mtu)
}

// packetWriteError marks a bad individual IP packet. The endpoint write pump
// drops these without treating the TUN device itself as dead.
type packetWriteError struct {
	message string
}

func (e *packetWriteError) Error() string { return e.message }

func (c *tunConn) Read(b []byte) (n int, err error) {
	offset := device.MessageTransportHeaderSize
	// MaxSegmentSize is WireGuard's UDP/GSO transport size, not an IP packet
	// limit. Size the scratch buffer from the caller's buffer so jumbo packets
	// are returned intact instead of being silently discarded.
	bytes := make([]byte, max(config.LPoolSize, len(b)+offset))

	var size int
	size, err = c.ifce.Read(bytes[:], offset)
	if err != nil {
		return 0, err
	}
	if size == 0 {
		return 0, nil
	}
	if size < 0 || size > len(bytes)-offset {
		return 0, fmt.Errorf("invalid tun packet size %d", size)
	}
	return copy(b, bytes[offset:offset+size]), nil
}

func (c *tunConn) Write(b []byte) (n int, err error) {
	if len(b) < device.MessageTransportHeaderSize {
		return 0, &packetWriteError{message: fmt.Sprintf("packet too short: %d < %d", len(b), device.MessageTransportHeaderSize)}
	}
	maxPayload := config.LPoolSize - device.MessageTransportOffsetContent
	// MTU is normalized at construction and then read from shared atomic
	// state. Never query the device per packet: besides costing an ioctl, that
	// can disagree with the endpoint's configured MTU.
	mtu := c.currentMTU()
	if mtu < maxPayload {
		maxPayload = mtu
	}
	if len(b) > maxPayload {
		// device.MaxSegmentSize is WireGuard's UDP transport buffer size (2200
		// on Android), not the TUN MTU; never use it to reject IP packets.
		return 0, &packetWriteError{message: fmt.Sprintf("packet too large: %d > %d", len(b), maxPayload)}
	}
	bytes := make([]byte, config.LPoolSize)

	copy(bytes[device.MessageTransportOffsetContent:], b)

	written, err := c.ifce.Write(bytes[:device.MessageTransportOffsetContent+len(b)], device.MessageTransportOffsetContent)
	if err != nil {
		return 0, err
	}
	if written < len(b) {
		return 0, io.ErrShortWrite
	}
	// Native TUN implementations disagree on whether their result includes
	// transport or packet-information headers. A successful device write means
	// the complete packet was accepted; net.Conn must report payload bytes only.
	return len(b), nil
}

func (c *tunConn) Close() (err error) {
	return c.ifce.Close()
}

func (c *tunConn) LocalAddr() net.Addr {
	return c.addr
}

func (c *tunConn) RemoteAddr() net.Addr {
	return &net.IPAddr{}
}

func (c *tunConn) SetDeadline(time.Time) error {
	return &net.OpError{Op: "set", Net: "tun", Source: nil, Addr: nil, Err: errors.New("deadline not supported")}
}

func (c *tunConn) SetReadDeadline(time.Time) error {
	return &net.OpError{Op: "set", Net: "tun", Source: nil, Addr: nil, Err: errors.New("read deadline not supported")}
}

func (c *tunConn) SetWriteDeadline(time.Time) error {
	return &net.OpError{Op: "set", Net: "tun", Source: nil, Addr: nil, Err: errors.New("write deadline not supported")}
}

// AddRoutes for outer called
func AddRoutes(tunName string, routes ...Route) error {
	return addTunRoutes(tunName, routes...)
}
