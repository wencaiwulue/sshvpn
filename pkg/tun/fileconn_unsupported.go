//go:build !linux && !darwin

package tun

import (
	"fmt"
	"net"
)

// NewFileConn is the fd-based TUN entry point used on Android, where
// VpnService hands the app an established TUN fd instead of letting it
// open /dev/net/tun. wireguard-go only implements fd-based TUN creation
// on linux (android included) and darwin; other platforms have no
// fd-based path, so the name exists (pkg/mobile depends on it) but
// always returns an error.
func NewFileConn(fd int, mtu int) (net.Conn, error) {
	return nil, fmt.Errorf("tun from fd %d: not supported on this platform", fd)
}
