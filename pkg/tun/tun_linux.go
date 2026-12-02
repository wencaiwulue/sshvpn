//go:build linux

package tun

import (
	"fmt"
	"net"
	"os/exec"
	"strings"

	log "github.com/sirupsen/logrus"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/wencaiwulue/sship/pkg/config"
)

// createTun creates the TUN device and configures it (mtu, addresses, up,
// routes) via the iproute2 `ip` command, replacing the docker/libcontainer
// netlink helpers previously used. Mirrors the darwin implementation, which
// shells out to ifconfig/route.
func createTun(cfg Config) (conn net.Conn, itf *net.Interface, err error) {
	if cfg.Addr == "" && cfg.Addr6 == "" {
		err = fmt.Errorf("ipv4 address and ipv6 address can not be empty at same time")
		return
	}

	var ipv4, ipv6 net.IP

	mtu := cfg.MTU
	if mtu <= 0 {
		mtu = config.DefaultMTU
	}

	var interfaces []net.Interface
	interfaces, err = net.Interfaces()
	if err != nil {
		return
	}
	maxIndex := -1
	for _, i := range interfaces {
		ifIndex := -1
		_, err := fmt.Sscanf(i.Name, "utun%d", &ifIndex)
		if err == nil && ifIndex >= 0 && maxIndex < ifIndex {
			maxIndex = ifIndex
		}
	}
	var device tun.Device
	if device, err = tun.CreateTUN(fmt.Sprintf("utun%d", maxIndex+1), mtu); err != nil {
		return
	}

	var name string
	name, err = device.Name()
	if err != nil {
		return
	}
	// Fail fast if the interface is not visible to the kernel yet.
	if _, err = net.InterfaceByName(name); err != nil {
		err = fmt.Errorf("could not find interface name: %s", err)
		return
	}

	if err = ipCmd("link set dev %s mtu %d", name, mtu); err != nil {
		err = fmt.Errorf("can not setup mtu %d to device %s : %v", mtu, name, err)
		return
	}

	if cfg.Addr != "" {
		var ipv4CIDR *net.IPNet
		if ipv4, ipv4CIDR, err = net.ParseCIDR(cfg.Addr); err != nil {
			return
		}
		if err = ipCmd("addr add %s dev %s", ipv4CIDR.String(), name); err != nil {
			err = fmt.Errorf("can not set ipv4 address %s to device %s : %v", ipv4.String(), name, err)
			return
		}
	}

	if cfg.Addr6 != "" {
		var ipv6CIDR *net.IPNet
		if ipv6, ipv6CIDR, err = net.ParseCIDR(cfg.Addr6); err != nil {
			return
		}
		if err = ipCmd("addr add %s dev %s", ipv6CIDR.String(), name); err != nil {
			err = fmt.Errorf("can not setup ipv6 address %s to device %s : %v", ipv6.String(), name, err)
			return
		}
	}

	if err = ipCmd("link set dev %s up", name); err != nil {
		err = fmt.Errorf("can not up device %s : %v", name, err)
		return
	}

	if err = addTunRoutes(name, cfg.Routes...); err != nil {
		return
	}

	if itf, err = net.InterfaceByName(name); err != nil {
		return
	}

	conn = &tunConn{
		ifce:  device,
		mtu:   mtu,
		addr:  &net.IPAddr{IP: ipv4},
		addr6: &net.IPAddr{IP: ipv6},
	}
	return
}

func addTunRoutes(ifName string, routes ...Route) error {
	for _, route := range routes {
		if route.Dst.String() == "" {
			continue
		}
		// iproute2 needs the -6 flag to install an IPv6 route into the
		// right table; `ip route add` auto-detects it on modern versions,
		// but pass it explicitly for older ones.
		family := ""
		if route.Dst.IP.To4() == nil {
			family = "-6"
		}
		cmd := fmt.Sprintf("ip %s route add %s dev %s", family, route.Dst.String(), ifName)
		log.Debugf("[tun] %s", cmd)
		args := strings.Fields(cmd)
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		// Tolerate a route that already exists, like the old netlink
		// helper did (syscall.EEXIST).
		if err != nil && !strings.Contains(strings.ToLower(string(out)), "file exists") {
			return fmt.Errorf("%s: %v: %s", cmd, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// ipCmd runs `ip <format>` and logs the command.
func ipCmd(format string, a ...interface{}) error {
	cmd := fmt.Sprintf("ip "+format, a...)
	log.Debugf("[tun] %s", cmd)
	args := strings.Fields(cmd)
	if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v: %s", cmd, err, strings.TrimSpace(string(out)))
	}
	return nil
}
