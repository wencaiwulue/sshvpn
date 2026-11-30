package config

import "fmt"

type ProxyType string

const (
	ProxyTypePAC    = ProxyType("pac")
	ProxyTypeGlobal = ProxyType("global")
)

// DefaultPort is the sshvpn server loopback port (replaces tcp/udp port pair).
const DefaultPort = 56788

// Deprecated: TCPPort/UDPPort are the pre-v1.1 port pair, kept only until the
// old client command is rewritten in Task 11. Do not use in new code.
var (
	TCPPort = 56788
	UDPPort = 56789
)

// DefaultMTU mirrors kubevpn's tun MTU default.
const DefaultMTU = 1500 - 20 - 8 - 21

// SPoolSize/LPoolSize mirror kubevpn's buffer pool sizes.
const (
	SPoolSize = 32 * 1024
	LPoolSize = 64 * 1024
)

type StackType string

const (
	SingleStackIPv4 = StackType("ipv4")
	SingleStackIPv6 = StackType("ipv6")
	DualStack       = StackType("dual")
)

// DefaultServerListenAddr returns the default loopback listen address of the
// sshvpn server, reached via the sshd-authenticated forward connection.
func DefaultServerListenAddr() string { return fmt.Sprintf("127.0.0.1:%d", DefaultPort) }
