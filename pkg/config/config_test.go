package config

import (
	"os"
	"path/filepath"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

const clientYAML = `
ssh:
  addr: 203.0.113.10:22
  username: root
  keyfile: ~/.ssh/id_rsa
mode: pac
pac: /etc/sship/proxy.pac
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
	if cfg.Mode != "pac" || cfg.PAC != "/etc/sship/proxy.pac" {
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

func TestValidatePacUsesBuiltInWhenPathEmpty(t *testing.T) {
	// mode=pac without a path falls back to the built-in rules (no error).
	cfg := DefaultClientConfig()
	cfg.Mode = string(ProxyTypePAC)
	cfg.SSH.Addr = "203.0.113.10:22"
	if err := cfg.Apply(); err != nil {
		t.Errorf("pac mode without a path must use built-in rules, got: %v", err)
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

func TestInvalidLogLevelWarns(t *testing.T) {
	logger := log.StandardLogger()
	originalOut := logger.Out
	originalLevel := logger.Level
	originalHooks := make(log.LevelHooks, len(logger.Hooks))
	for level, hooks := range logger.Hooks {
		originalHooks[level] = append([]log.Hook(nil), hooks...)
	}
	hook := logtest.NewGlobal()
	defer func() {
		logger.SetOutput(originalOut)
		logger.SetLevel(originalLevel)
		logger.ReplaceHooks(originalHooks)
	}()

	tests := []struct {
		name  string
		apply func() error
	}{
		{
			name: "client",
			apply: func() error {
				cfg := DefaultClientConfig()
				cfg.SSH.Addr = "203.0.113.10:22"
				cfg.LogLevel = "bogus"
				return cfg.Apply()
			},
		},
		{
			name: "server",
			apply: func() error {
				cfg := DefaultServerConfig()
				cfg.LogLevel = "bogus"
				return cfg.Apply()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hook.Reset()
			logger.SetLevel(log.ErrorLevel)
			if err := tt.apply(); err != nil {
				t.Fatalf("Apply() error = %v", err)
			}
			entry := hook.LastEntry()
			if entry == nil {
				t.Fatal("Apply() did not log an invalid log-level warning")
			}
			if entry.Level != log.WarnLevel {
				t.Errorf("log level = %s, want warning", entry.Level)
			}
			if entry.Message != `invalid log-level "bogus", using info` {
				t.Errorf("log message = %q", entry.Message)
			}
			if got := log.GetLevel(); got != log.InfoLevel {
				t.Errorf("effective log level = %s, want info", got)
			}
		})
	}
}
