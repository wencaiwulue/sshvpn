package tun

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/gopacket/layers"
	log "github.com/sirupsen/logrus"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/config"
)

var _ stack.LinkEndpoint = (*tunEndpoint)(nil)

const packetDropLogInterval = 10 * time.Second

// tunEndpoint /Users/naison/go/pkg/mod/gvisor.dev/gvisor@v0.0.0-20220422052705-39790bd3a15a/pkg/tcpip/link/tun/device.go:122
type tunEndpoint struct {
	tun            net.Conn
	once           sync.Once
	attached       atomic.Bool
	closeRequested atomic.Bool
	actor          *lifecycle.Actor
	endpoint       *channel.Endpoint
	// mtu is the caller-configured link MTU (engine Config.MTU / the
	// VpnService MTU on Android), NOT a fixed constant: gVisor sizes its
	// segments from MTU(), and frames larger than the real device MTU are
	// dropped silently by the kernel. For tunConn this atomic is shared with
	// the connection's write-side packet validation.
	mtu *atomic.Uint32
	// dead closes exactly once, when either pump goroutine exits
	// (whatever the reason: TUN conn closed under us, a failed
	// tun.Write, or ctx cancellation). Callers observe it to detect a
	// dead link — the stack itself keeps running.
	dead     chan struct{}
	deadOnce sync.Once

	// Packet-drop diagnostics are owned by the queue->tun pump goroutine.
	// Suppressed drops are aggregated into the next warning after the interval.
	dropLogInterval time.Duration
	dropLogLast     time.Time
	dropLogPending  int
	dropLogNow      func() time.Time
}

// markDead closes the endpoint's dead channel exactly once. It is deferred
// by both pump goroutines, so the first pump exit is observable however the
// pumps die.
func (e *tunEndpoint) markDead() {
	e.deadOnce.Do(func() { close(e.dead) })
}

func isPacketWriteError(err error) bool {
	var packetErr *packetWriteError
	return errors.As(err, &packetErr) ||
		errors.Is(err, io.ErrShortWrite) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.EMSGSIZE)
}

// logPacketDrop emits at most one warning per interval. The count includes the
// current drop and every drop suppressed since the previous warning.
func (e *tunEndpoint) logPacketDrop(err error) {
	now := e.dropLogNow()
	e.dropLogPending++
	if !e.dropLogLast.IsZero() && now.Sub(e.dropLogLast) < e.dropLogInterval {
		return
	}
	count := e.dropLogPending
	e.dropLogPending = 0
	e.dropLogLast = now
	log.Warnf("[TUN] dropped %d packet(s); last write error: %v", count, err)
}

// WritePackets writes packets. Must not be called with an empty list of
// packet buffers.
//
// WritePackets may modify the packet buffers, and takes ownership of the PacketBufferList.
// it is not safe to use the PacketBufferList after a call to WritePackets.
func (e *tunEndpoint) WritePackets(p stack.PacketBufferList) (int, tcpip.Error) {
	return e.endpoint.WritePackets(p)
}

// MTU is the maximum transmission unit for this endpoint: the value the
// caller configured (the engine's Config.MTU). It is usually dictated by the
// backing device; when such a physical network doesn't exist, the limit is
// generally 64k, which includes the maximum size of an IP packet.
func (e *tunEndpoint) MTU() uint32 {
	return e.mtu.Load()
}

// MaxHeaderLength returns the maximum size the data link (and
// lower level layers combined) headers can have. Higher levels use this
// information to reserve space in the front of the packets they're
// building.
func (e *tunEndpoint) MaxHeaderLength() uint16 {
	return 0
}

// LinkAddress returns the link address (typically a MAC) of the
// endpoint.
func (e *tunEndpoint) LinkAddress() tcpip.LinkAddress {
	return e.endpoint.LinkAddress()
}

// Capabilities returns the set of capabilities supported by the
// endpoint.
func (e *tunEndpoint) Capabilities() stack.LinkEndpointCapabilities {
	return e.endpoint.LinkEPCapabilities
}

// Attach attaches the data link layer endpoint to the network-layer
// dispatcher of the stack.
//
// Attach is called with a nil dispatcher when the endpoint's NIC is being
// removed.
func (e *tunEndpoint) Attach(dispatcher stack.NetworkDispatcher) {
	e.endpoint.Attach(dispatcher)
	e.once.Do(func() {
		e.attached.Store(true)
		if !e.actor.Go("tun-write", func(ctx context.Context) {
			defer e.markDead()
			e.writePump(ctx)
		}) {
			e.markDead()
		}
		if !e.actor.Go("tun-read", func(ctx context.Context) {
			defer e.markDead()
			e.readPump(ctx)
		}) {
			e.markDead()
		}
	})
}

func (e *tunEndpoint) writePump(ctx context.Context) {
	// queue --> tun
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		read := e.endpoint.ReadContext(ctx)
		if read == nil {
			// Context cancelled or the endpoint's queue was closed
			// (stack teardown): stop the pump.
			return
		}
		bb := read.ToView().AsSlice()
		_, err := e.tun.Write(bb)
		if err != nil {
			if isPacketWriteError(err) {
				// Malformed/oversized packets, short writes, and the OS's
				// per-packet EINVAL/EMSGSIZE errors drop only this datagram.
				// Device-closed and other connection errors remain fatal.
				e.logPacketDrop(err)
				continue
			}
			// The TUN conn can be closed under us (e.g. Android
			// closing the VpnService fd). The data path must never
			// take the process down (v1.1.0 spec: no process-exit
			// logging in the data path) — log and stop the pump.
			log.Errorf("[TUN] failed to write data to tun device: %v", err)
			return
		}
	}
}

func (e *tunEndpoint) readPump(ctx context.Context) {
	// tun --> dispatcher
	// full(all use gvisor), mix(cluster network use gvisor), raw(not use gvisor)
	// The buffer is reused across reads: buffer.MakeWithData below copies
	// the packet into gvisor's own storage before InjectInbound, so the
	// read buffer is free for the next tun read.
	buf := make([]byte, config.LPoolSize)
	for {
		read, err := e.tun.Read(buf)
		if err != nil {
			// if context is still going
			if ctx.Err() == nil {
				// The TUN conn was closed under us while the engine
				// was still running (e.g. Android revoking the
				// VpnService fd). Never fatal: log and stop the pump.
				// The deferred markDead closes the endpoint's dead
				// channel, and the engine selects on it in run() to
				// report "link closed" through Done().
				log.Errorf("[TUN]: read from tun failed: %v", err)
			} else {
				log.Info("tun device closed")
			}
			return
		}
		if read == 0 {
			log.Warnf("[TUN]: read from tun length is %d", read)
			continue
		}
		// Try to determine network protocol number, default zero.
		var protocol tcpip.NetworkProtocolNumber
		var ipProtocol int
		var src, dst net.IP
		// TUN interface with IFF_NO_PI enabled, thus
		// we need to determine protocol from version field
		version := buf[0] >> 4
		if version == 4 {
			protocol = header.IPv4ProtocolNumber
			ipHeader, err := ipv4.ParseHeader(buf[:read])
			if err != nil {
				log.Errorf("parse ipv4 header failed: %s", err.Error())
				continue
			}
			ipProtocol = ipHeader.Protocol
			src = ipHeader.Src
			dst = ipHeader.Dst
		} else if version == 6 {
			protocol = header.IPv6ProtocolNumber
			ipHeader, err := ipv6.ParseHeader(buf[:read])
			if err != nil {
				log.Errorf("parse ipv6 header failed: %s", err.Error())
				continue
			}
			ipProtocol = ipHeader.NextHeader
			src = ipHeader.Src
			dst = ipHeader.Dst
		} else {
			log.Debugf("[TUN-gvisor] unknown packet version %d", version)
			continue
		}
		// only tcp and udp needs to distinguish transport engine
		//   gvisor: all network use gvisor
		//   mix: cluster network use gvisor, diy network use raw
		//   raw: all network use raw
		if ipProtocol == int(layers.IPProtocolUDP) || ipProtocol == int(layers.IPProtocolUDPLite) || ipProtocol == int(layers.IPProtocolTCP) {
			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
				ReserveHeaderBytes: 0,
				Payload:            buffer.MakeWithData(buf[:read]),
			})
			e.endpoint.InjectInbound(protocol, pkt)
			if log.IsLevelEnabled(log.DebugLevel) {
				log.Debugf("[TUN-%s] IP-Protocol: %s, SRC: %s, DST: %s, Length: %d", layers.IPProtocol(ipProtocol).String(), layers.IPProtocol(ipProtocol).String(), src.String(), dst, read)
			}
		} else {
			if log.IsLevelEnabled(log.DebugLevel) {
				log.Debugf("[TUN-RAW] IP-Protocol: %s, SRC: %s, DST: %s, Length: %d", layers.IPProtocol(ipProtocol).String(), src.String(), dst, read)
			}
		}
	}
}

// IsAttached returns whether a NetworkDispatcher is attached to the
// endpoint.
func (e *tunEndpoint) IsAttached() bool {
	return e.endpoint.IsAttached()
}

// Wait waits for any worker goroutines owned by the endpoint to stop.
//
// For now, requesting that an endpoint's worker goroutine(s) stop is
// implementation specific.
//
// Wait will not block if the endpoint hasn't started any goroutines
// yet, even if it might later.
func (e *tunEndpoint) Wait() {
	if e.attached.Load() || e.closeRequested.Load() {
		_ = e.actor.Wait()
	}
}

// TerminalError returns a worker panic after the endpoint's pumps have exited.
// Normal cancellation returns nil.
func (e *tunEndpoint) TerminalError() error {
	if !e.attached.Load() && !e.closeRequested.Load() {
		return nil
	}
	return e.actor.Wait()
}

// ARPHardwareType returns the ARPHRD_TYPE of the link endpoint.
//
// See:
// https://github.com/torvalds/linux/blob/aa0c9086b40c17a7ad94425b3b70dd1fdd7497bf/include/uapi/linux/if_arp.h#L30
func (e *tunEndpoint) ARPHardwareType() header.ARPHardwareType {
	return header.ARPHardwareNone
}

// AddHeader adds a link layer header to the packet if required.
func (e *tunEndpoint) AddHeader(pkt *stack.PacketBuffer) {
}

// ParseHeader parses the link layer header of the packet. The endpoint adds
// no link header, so parsing always succeeds.
func (e *tunEndpoint) ParseHeader(pkt *stack.PacketBuffer) bool {
	return true
}

// SetMTU updates the maximum transmission unit for the endpoint and, through
// the shared atomic, tunConn's write-side validation at the same time.
func (e *tunEndpoint) SetMTU(mtu uint32) {
	e.mtu.Store(mtu)
	e.endpoint.SetMTU(mtu)
}

// SetLinkAddress updates the link address (typically a MAC) of the endpoint.
func (e *tunEndpoint) SetLinkAddress(addr tcpip.LinkAddress) {
	e.endpoint.SetLinkAddress(addr)
}

// Close closes the endpoint and cancels both pumps. The TUN connection is
// owned by the engine's shutdown sequence and is deliberately not closed here.
func (e *tunEndpoint) Close() {
	e.closeRequested.Store(true)
	e.endpoint.Close()
	e.actor.Cancel()
}

// SetOnCloseAction sets the action executed before closing the endpoint. The
// TUN device is owned by the caller, so there is nothing to destroy.
func (e *tunEndpoint) SetOnCloseAction(func()) {
}

// NewTunEndpoint returns a gVisor link endpoint pumping packets between tun
// and the stack, plus the endpoint's death channel. mtu is the link MTU the
// stack will use (MTU() reports it back); pass the real device MTU — the
// TUN conn's, not a constant. The channel closes once when either pump
// goroutine exits — the TUN conn dying under us (e.g. Android revoking the
// VpnService fd), a failed tun.Write, or ctx cancellation — so a caller
// that only watches the SSH session can still observe a dead data path. The
// pumps start in Attach; until then the channel never closes.
func NewTunEndpoint(ctx context.Context, tun net.Conn, mtu uint32) (stack.LinkEndpoint, <-chan struct{}) {
	addr, _ := tcpip.ParseMACAddress("02:03:03:04:05:06")
	if mtu == 0 {
		mtu = defaultTunMTU
	}
	mtuState := new(atomic.Uint32)
	if conn, ok := tun.(*tunConn); ok {
		if conn.mtuState == nil {
			conn.mtuState = new(atomic.Uint32)
		}
		mtuState = conn.mtuState
	}
	mtuState.Store(mtu)
	e := &tunEndpoint{
		tun:             tun,
		mtu:             mtuState,
		endpoint:        channel.New(1024, mtu, addr),
		dead:            make(chan struct{}),
		dropLogInterval: packetDropLogInterval,
		dropLogNow:      time.Now,
	}
	e.actor = lifecycle.Start(ctx, "tun-endpoint", func(ctx context.Context, _ *lifecycle.Actor) error {
		select {
		case <-ctx.Done():
			return nil
		case <-e.dead:
			return nil
		}
	})
	return e, e.dead
}
