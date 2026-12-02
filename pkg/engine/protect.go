// Package engine is the sship data-plane core: SSH dial, yamux tunnel,
// gVisor forwarding. It is agnostic to where the TUN endpoint comes from
// (CLI creates it via /dev/net/tun; Android passes a VpnService fd) and to
// how DNS is configured (CLI rewrites resolv.conf; Android uses
// VpnService.Builder).
package engine

import (
	"net"
	"sync"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
)

var protectFailureLog struct {
	sync.Mutex
	last time.Time
}

func logProtectFailure(err error) {
	now := time.Now()
	protectFailureLog.Lock()
	if !protectFailureLog.last.IsZero() && now.Sub(protectFailureLog.last) < time.Minute {
		protectFailureLog.Unlock()
		return
	}
	protectFailureLog.last = now
	protectFailureLog.Unlock()
	log.Warnf("socket protect failed: %v", err)
}

// SocketProtector excludes a socket from the VPN routing table. On Android
// this is VpnService.protect(fd); without it the app's own SSH/PAC-direct
// connections would loop back into the VPN. A nil protector means "no VPN
// exists" (CLI case) and protection is skipped.
type SocketProtector interface {
	Protect(fd int) error
}

// NewProtectedDialer returns a TCP dialer whose sockets are passed to p
// before connect. Nil p returns an equivalent unprotected dialer.
func NewProtectedDialer(p SocketProtector) *net.Dialer {
	return &net.Dialer{
		Timeout:   sshDialTimeout,
		KeepAlive: sshKeepAliveTime,
		Control: func(network, address string, c syscall.RawConn) error {
			if p == nil {
				return nil
			}
			return c.Control(func(fd uintptr) {
				// best effort: a failed protect only means the socket may
				// route through the VPN; addDisallowedApplication is the
				// second line of defense on Android.
				if err := p.Protect(int(fd)); err != nil {
					logProtectFailure(err)
				}
			})
		},
	}
}
