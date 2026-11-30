package tun

import "net"

// Route is a route entry to install on the TUN device.
type Route struct {
	Dst net.IPNet
	GW  net.IP
}
