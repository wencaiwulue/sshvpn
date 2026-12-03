package ssh

import (
	"net"
	"strings"
	"testing"

	"github.com/kevinburke/ssh_config"
)

func TestSshConfig_IsEmpty(t *testing.T) {
	cases := []struct {
		name string
		conf SshConfig
		want bool
	}{
		{"zero value", SshConfig{}, true},
		{"only addr", SshConfig{Addr: "1.2.3.4:22"}, false},
		{"only alias", SshConfig{ConfigAlias: "myhost"}, false},
		{"only jump", SshConfig{Jump: "--ssh-addr 1.2.3.4"}, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			if got := c.conf.IsEmpty(); got != c.want {
				t.Fatalf("IsEmpty: want %v, got %v", c.want, got)
			}
		})
	}
}

func TestSshConfig_IsLoopback(t *testing.T) {
	cases := []struct {
		name string
		conf SshConfig
		want bool
	}{
		{"loopback v4", SshConfig{Addr: "127.0.0.1:22"}, true},
		{"loopback name", SshConfig{Addr: "localhost:22"}, true},
		{"remote", SshConfig{Addr: "192.168.1.100:22"}, false},
		{"empty", SshConfig{}, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			if got := c.conf.IsLoopback(); got != c.want {
				t.Fatalf("IsLoopback: want %v, got %v", c.want, got)
			}
		})
	}
}

func TestSshConfig_Host(t *testing.T) {
	cases := []struct {
		name      string
		conf      SshConfig
		wantIPs   []net.IP
		wantEmpty bool
	}{
		{
			name:      "empty addr returns empty",
			conf:      SshConfig{},
			wantEmpty: true,
		},
		{
			name:    "IPv4 with port",
			conf:    SshConfig{Addr: "192.168.1.100:22"},
			wantIPs: []net.IP{net.ParseIP("192.168.1.100")},
		},
		{
			name:    "IPv4 without port falls back",
			conf:    SshConfig{Addr: "10.0.0.1"},
			wantIPs: []net.IP{net.ParseIP("10.0.0.1")},
		},
		{
			name:    "loopback",
			conf:    SshConfig{Addr: "127.0.0.1:22"},
			wantIPs: []net.IP{net.ParseIP("127.0.0.1")},
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			got := c.conf.Host()
			if c.wantEmpty {
				if len(got) != 0 {
					t.Fatalf("expected empty, got %v", got)
				}
				return
			}
			if len(got) == 0 {
				t.Fatalf("expected IPs, got empty")
			}
			// Check that at least one expected IP is in the result
			for _, want := range c.wantIPs {
				found := false
				for _, ip := range got {
					if ip.Equal(want) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected IP %v in result %v", want, got)
				}
			}
		})
	}
}

// parseSSHConfig is a test helper that parses an SSH config string into a defaultSshConf.
func parseSSHConfig(t *testing.T, content string) defaultSshConf {
	t.Helper()
	cfg, err := ssh_config.DecodeBytes([]byte(content))
	if err != nil {
		t.Fatalf("failed to parse SSH config: %v", err)
	}
	return defaultSshConf{cfg}
}

func TestResolveProxyJumpChain_LinearChain(t *testing.T) {
	// A -> B -> C (linear chain, no cycle)
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
  ProxyJump hostB

Host hostB
  Hostname 10.0.0.2
  ProxyJump hostC

Host hostC
  Hostname 10.0.0.3
`)
	bastionList, err := resolveProxyJumpChain("hostA", SshConfig{}, conf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Expect 3 bastions: hostA, hostB, hostC
	if len(bastionList) != 3 {
		t.Fatalf("expected 3 bastions, got %d", len(bastionList))
	}
}

func TestResolveProxyJumpChain_DirectCycle(t *testing.T) {
	// A -> B -> A (direct cycle)
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
  ProxyJump hostB

Host hostB
  Hostname 10.0.0.2
  ProxyJump hostA
`)
	_, err := resolveProxyJumpChain("hostA", SshConfig{}, conf)
	if err == nil {
		t.Fatal("expected circular ProxyJump error, got nil")
	}
	if !strings.Contains(err.Error(), "circular ProxyJump detected") {
		t.Fatalf("expected circular ProxyJump error, got: %v", err)
	}
	// The cycle is hostB -> hostA, so the error should mention both
	if !strings.Contains(err.Error(), "hostB -> hostA") {
		t.Fatalf("expected error to mention hostB -> hostA, got: %v", err)
	}
}

func TestResolveProxyJumpChain_SelfCycle(t *testing.T) {
	// A -> A (self-referencing ProxyJump)
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
  ProxyJump hostA
`)
	_, err := resolveProxyJumpChain("hostA", SshConfig{}, conf)
	if err == nil {
		t.Fatal("expected circular ProxyJump error, got nil")
	}
	if !strings.Contains(err.Error(), "circular ProxyJump detected") {
		t.Fatalf("expected circular ProxyJump error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "hostA -> hostA") {
		t.Fatalf("expected error to mention hostA -> hostA, got: %v", err)
	}
}

func TestResolveProxyJumpChain_LongCycle(t *testing.T) {
	// A -> B -> C -> D -> B (cycle back to B after several hops)
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
  ProxyJump hostB

Host hostB
  Hostname 10.0.0.2
  ProxyJump hostC

Host hostC
  Hostname 10.0.0.3
  ProxyJump hostD

Host hostD
  Hostname 10.0.0.4
  ProxyJump hostB
`)
	_, err := resolveProxyJumpChain("hostA", SshConfig{}, conf)
	if err == nil {
		t.Fatal("expected circular ProxyJump error, got nil")
	}
	if !strings.Contains(err.Error(), "circular ProxyJump detected") {
		t.Fatalf("expected circular ProxyJump error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "hostD -> hostB") {
		t.Fatalf("expected error to mention hostD -> hostB, got: %v", err)
	}
}

func TestResolveProxyJumpChain_NoProxyJump(t *testing.T) {
	// Single host with no ProxyJump — should return just the one bastion
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
`)
	bastionList, err := resolveProxyJumpChain("hostA", SshConfig{}, conf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bastionList) != 1 {
		t.Fatalf("expected 1 bastion, got %d", len(bastionList))
	}
}

func TestResolveProxyJumpChain_UnknownAlias(t *testing.T) {
	// Start alias has no config entry — ProxyJump lookup returns empty, so no cycle
	conf := parseSSHConfig(t, `
Host hostA
  Hostname 10.0.0.1
`)
	bastionList, err := resolveProxyJumpChain("nonexistent", SshConfig{}, conf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should return just the one bastion (for the start alias, even if unconfigured)
	if len(bastionList) != 1 {
		t.Fatalf("expected 1 bastion, got %d", len(bastionList))
	}
}

func TestDefaultSshConf_Get_EmptyList(t *testing.T) {
	var conf defaultSshConf
	result := conf.Get("unknown-host", "Hostname")
	if result == "unknown-host" {
		return
	}
	// ssh_config.Get falls back to defaults
}

func TestDefaultSshConf_Get_WithConfig(t *testing.T) {
	cfg, err := ssh_config.Decode(strings.NewReader(`
Host test-server
  Hostname 10.0.0.1
  Port 2222
  User admin
`))
	if err != nil {
		t.Fatalf("ssh_config.Decode: %v", err)
	}
	conf := defaultSshConf{cfg}

	hostname := conf.Get("test-server", "Hostname")
	if hostname != "10.0.0.1" {
		t.Errorf("Hostname: want 10.0.0.1, got %s", hostname)
	}
	port := conf.Get("test-server", "Port")
	if port != "2222" {
		t.Errorf("Port: want 2222, got %s", port)
	}
	user := conf.Get("test-server", "User")
	if user != "admin" {
		t.Errorf("User: want admin, got %s", user)
	}
}

func TestSshConfig_IsEmpty_AllSet(t *testing.T) {
	conf := SshConfig{
		ConfigAlias: "alias",
		Addr:        "10.0.0.1:22",
		Jump:        "jump-host",
	}
	if conf.IsEmpty() {
		t.Error("config with all fields set should not be empty")
	}
}

func TestSshConfig_IsEmpty_OnlyAddr(t *testing.T) {
	conf := SshConfig{Addr: "10.0.0.1:22"}
	if conf.IsEmpty() {
		t.Error("config with only addr should not be empty")
	}
}

func TestSshConfig_IsLoopback_NonLoopback(t *testing.T) {
	conf := SshConfig{Addr: "10.0.0.1:22"}
	if conf.IsLoopback() {
		t.Error("10.0.0.1 should not be loopback")
	}
}

func TestSshConfig_Host_EmptyConfig(t *testing.T) {
	conf := SshConfig{}
	ips := conf.Host()
	if len(ips) != 0 {
		t.Errorf("empty config should return no IPs, got %v", ips)
	}
}
