package config

import (
	"fmt"
	"net"
	"os"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// ClientConfig is the client-side configuration. YAML fields map 1:1 to CLI flags.
type ClientConfig struct {
	SSH       ssh.SshConfig `yaml:"ssh"`
	Mode      string        `yaml:"mode"`  // global | pac
	PAC       string        `yaml:"pac"`   // local path or http(s) URL
	Stack     string        `yaml:"stack"` // ipv4 | ipv6 | dual
	ExtraCIDR []string      `yaml:"extra-cidr"`
	Port      int           `yaml:"port"` // server loopback port
	LogLevel  string        `yaml:"log-level"`
	// InstallServer auto-installs and starts the server on the remote host
	// over SSH when nothing is listening on the loopback port (opt-in).
	InstallServer bool `yaml:"install-server"`
	// Version is the CLI's own version, injected by the command layer to pick
	// the matching server release for --install-server. Not a config-file key.
	Version string `yaml:"-"`
}

func DefaultClientConfig() *ClientConfig {
	return &ClientConfig{
		Mode:     string(ProxyTypeGlobal),
		Stack:    string(DualStack),
		Port:     DefaultPort,
		LogLevel: "debug",
		// CLI silently auto-installs the server when it isn't running.
		// Opt out with --install-server=false or install-server: false.
		InstallServer: true,
	}
}

func LoadClientConfig(path string) (*ClientConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := DefaultClientConfig()
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Apply validates the config and applies side effects (log level).
func (c *ClientConfig) Apply() error {
	switch c.Mode {
	case string(ProxyTypeGlobal), string(ProxyTypePAC):
	default:
		return fmt.Errorf("invalid mode %q, want global or pac", c.Mode)
	}
	// mode=pac with an empty pac path uses the built-in rules (see
	// pkg/mode/builtin.pac); an explicit path/URL overrides them.
	switch c.Stack {
	case string(SingleStackIPv4), string(SingleStackIPv6), string(DualStack):
	default:
		return fmt.Errorf("invalid stack %q, want ipv4/ipv6/dual", c.Stack)
	}
	for _, cidr := range c.ExtraCIDR {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("invalid extra-cidr %q: %v", cidr, err)
		}
	}
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("invalid port %d", c.Port)
	}
	if c.SSH.ConfigAlias == "" && c.SSH.Addr == "" && c.SSH.Jump == "" {
		return fmt.Errorf("ssh address, ssh alias or jump is required")
	}
	if lvl, err := log.ParseLevel(c.LogLevel); err == nil {
		log.SetLevel(lvl)
	} else {
		log.SetLevel(log.InfoLevel)
		log.Warnf("invalid log-level %q, using info", c.LogLevel)
	}
	return nil
}
