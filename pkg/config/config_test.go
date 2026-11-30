package config

import (
	"os"
	"path/filepath"
	"testing"
)

const clientYAML = `
ssh:
  addr: 203.0.113.10:22
  username: root
  keyfile: ~/.ssh/id_rsa
mode: pac
pac: /etc/sshvpn/proxy.pac
stack: ipv4
extra-cidr:
  - 192.168.0.0/24
port: 56799
log-level: debug
`

func TestLoadClientConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(p, []byte(clientYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadClientConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SSH.Addr != "203.0.113.10:22" || cfg.SSH.User != "root" {
		t.Errorf("ssh config: %+v", cfg.SSH)
	}
	if cfg.Mode != "pac" || cfg.PAC != "/etc/sshvpn/proxy.pac" {
		t.Errorf("mode/pac = %s/%s", cfg.Mode, cfg.PAC)
	}
	if cfg.Stack != "ipv4" {
		t.Errorf("stack = %s", cfg.Stack)
	}
	if len(cfg.ExtraCIDR) != 1 || cfg.ExtraCIDR[0] != "192.168.0.0/24" {
		t.Errorf("extra-cidr = %v", cfg.ExtraCIDR)
	}
	if cfg.Port != 56799 {
		t.Errorf("port = %d", cfg.Port)
	}
}

func TestDefaults(t *testing.T) {
	cfg := DefaultClientConfig()
	if cfg.Mode != string(ProxyTypeGlobal) {
		t.Errorf("default mode = %s", cfg.Mode)
	}
	if cfg.Stack != string(DualStack) {
		t.Errorf("default stack = %s", cfg.Stack)
	}
	if cfg.Port != DefaultPort {
		t.Errorf("default port = %d", cfg.Port)
	}
	if DefaultServerListenAddr() != "127.0.0.1:56788" {
		t.Errorf("server listen = %s", DefaultServerListenAddr())
	}
}

func TestValidatePacRequiresPath(t *testing.T) {
	cfg := DefaultClientConfig()
	cfg.Mode = string(ProxyTypePAC)
	cfg.SSH.Addr = "203.0.113.10:22"
	if err := cfg.Apply(); err == nil {
		t.Error("pac mode without pac path must fail validation")
	}
	cfg.PAC = "/tmp/p.pac"
	if err := cfg.Apply(); err != nil {
		t.Errorf("with pac path: %v", err)
	}
}

func TestValidateBadCIDR(t *testing.T) {
	cfg := DefaultClientConfig()
	cfg.SSH.Addr = "203.0.113.10:22"
	cfg.ExtraCIDR = []string{"not-a-cidr"}
	if err := cfg.Apply(); err == nil {
		t.Error("bad CIDR must fail validation")
	}
}

func TestValidateBadMode(t *testing.T) {
	cfg := DefaultClientConfig()
	cfg.SSH.Addr = "203.0.113.10:22"
	cfg.Mode = "bogus"
	if err := cfg.Apply(); err == nil {
		t.Error("bad mode must fail validation")
	}
}

func TestLoadServerConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(p, []byte("listen-addr: 127.0.0.1:56790\nlog-level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != "127.0.0.1:56790" || cfg.LogLevel != "warn" {
		t.Errorf("server cfg = %+v", cfg)
	}
}
