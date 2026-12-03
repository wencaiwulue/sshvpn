package ssh

import (
	"net"

	gossh "golang.org/x/crypto/ssh"
)

// SshConfig holds the configuration for an SSH connection including authentication credentials and jump host settings.
type SshConfig struct {
	Addr        string `yaml:"addr"`
	User        string `yaml:"username"`
	Password    string `yaml:"password"`
	Keyfile     string `yaml:"keyfile"`
	Jump        string `yaml:"jump"`
	ConfigAlias string `yaml:"config-alias"`
	// KnownHostsPath defaults to ~/.ssh/known_hosts when empty.
	KnownHostsPath string `yaml:"known-hosts-path"`
	// InsecureSkipHostKeyCheck restores the legacy accept-anything behavior.
	InsecureSkipHostKeyCheck bool `yaml:"insecure-skip-host-key-check"`
	// HostKeyCallback lets platform frontends install their own pinning policy
	// (Android uses per-profile TOFU). It is never serialized.
	HostKeyCallback *HostKeyCallbackConfig `yaml:"-"`
	// GSSAPI (yaml keys match the CLI flag names --gssapi-keytab /
	// --gssapi-password / --gssapi-cache)
	GSSAPIKeytabConf string `yaml:"gssapi-keytab"`
	GSSAPIPassword   string `yaml:"gssapi-password"`
	GSSAPICacheFile  string `yaml:"gssapi-cache"`
	// Dialer overrides the TCP dialer used for the primary SSH connection
	// (the engine injects a VPN-protecting dialer on Android). Configs
	// synthesized for the first locally-dialed hop of a jump/alias chain
	// inherit it; dials from a bastion onwards run server-side and are not
	// affected. Not serialized.
	Dialer *net.Dialer `yaml:"-"`
}

// HostKeyCallbackConfig carries a platform-specific callback behind a pointer
// so SshConfig remains comparable for callers that compare parsed configs.
type HostKeyCallbackConfig struct {
	Callback gossh.HostKeyCallback
}

// IsEmpty reports whether the SSH config has no address, alias, or jump host configured.
func (conf SshConfig) IsEmpty() bool {
	return conf.ConfigAlias == "" && conf.Addr == "" && conf.Jump == ""
}

// IsLoopback TODO support alias and proxyJump
func (conf SshConfig) IsLoopback() bool {
	for _, ip := range conf.Host() {
		if ip.IsLoopback() {
			return true
		}
	}
	return false
}

// Host resolves the SSH server address to a list of IP addresses via DNS lookup.
func (conf SshConfig) Host() []net.IP {
	if conf.Addr != "" {
		var host string
		var err error
		if host, _, err = net.SplitHostPort(conf.Addr); err != nil {
			host = conf.Addr
		}
		ip, err := net.LookupIP(host)
		if err != nil {
			return []net.IP{}
		}
		return ip
	}
	return []net.IP{}
}
