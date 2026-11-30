package config

type ProxyType string

const (
	ProxyTypePAC    = ProxyType("pac")
	ProxyTypeGlobal = ProxyType("global")
)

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

// temporary until Task 10 provides the real implementation
type ServerConfig struct {
	ListenAddr string
}

func DefaultServerListenAddr() string { return "127.0.0.1:56788" }

func DefaultServerConfig() *ServerConfig { return &ServerConfig{ListenAddr: DefaultServerListenAddr()} }

func LoadServerConfig(path string) (*ServerConfig, error) { return DefaultServerConfig(), nil }

func (c *ServerConfig) Apply() error { return nil }
