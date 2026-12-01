//go:build linux

package tun

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
	wgtun "golang.zx2c4.com/wireguard/tun"
)

// NewFileConn wraps an established TUN file descriptor in the same net.Conn
// wrapper the CLI listener uses. Android VpnService fds carry raw IP packets,
// so CreateUnmonitoredTUNFromFD is required: unlike CreateTUNFromFile it sets
// nopi=true, does not issue a setMTU ioctl, and starts no netlink monitor.
// Go's android GOOS also satisfies the linux build constraint.
//
// The fd's addressing and MTU are configured by VpnService.Builder, so the mtu
// argument is deliberately unused here and addr/addr6 stay empty. Real traffic
// verification remains the documented on-device smoke-test boundary.
func NewFileConn(fd int, _ int) (net.Conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("invalid tun fd %d", fd)
	}
	dev, _, err := wgtun.CreateUnmonitoredTUNFromFD(fd)
	if err != nil {
		// Kotlin detached this original fd before entering Go. Do not leave a
		// second os.File wrapper here: close the consumed descriptor directly.
		_ = unix.Close(fd)
		return nil, fmt.Errorf("tun from fd %d: %w", fd, err)
	}
	return &tunConn{
		ifce:  dev,
		addr:  &net.IPAddr{},
		addr6: &net.IPAddr{},
	}, nil
}
