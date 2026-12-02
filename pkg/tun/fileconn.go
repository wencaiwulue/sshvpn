//go:build darwin

package tun

import (
	"fmt"
	"net"
	"os"

	wgtun "golang.zx2c4.com/wireguard/tun"
)

// NewFileConn wraps an already-created TUN file descriptor (Android
// VpnService hands the app an fd instead of letting it open /dev/net/tun)
// in the same net.Conn wrapper the CLI listener uses, so the gVisor
// endpoint is identical for both paths.
//
// The fd's addressing is configured by the VpnService.Builder, not by us,
// so addr/addr6 stay empty; the real behavioral verification of fd-created
// TUNs is the on-device smoke test (CI APK), per the global constraints.
func NewFileConn(fd int, mtu int) (net.Conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("invalid tun fd %d", fd)
	}
	// os.NewFile transfers the original descriptor to Go. Kotlin detaches its
	// ParcelFileDescriptor before calling mobile.Engine.Start, so this is the
	// sole live owner even when device construction fails.
	file := os.NewFile(uintptr(fd), "tun")
	dev, err := wgtun.CreateTUNFromFile(file, mtu)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("tun from fd %d: %w", fd, err)
	}
	return &tunConn{
		ifce:  dev,
		mtu:   mtu,
		addr:  &net.IPAddr{},
		addr6: &net.IPAddr{},
	}, nil
}
