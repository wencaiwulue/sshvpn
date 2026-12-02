package ssh

import (
	"context"
	"net"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestJumpRecursionInheritsParentDialer proves the fix-forward from the Task
// 2 review: the jump-host config synthesized by parseJumpConfig inherits the
// parent's Dialer, so the first locally-dialed hop of a jump chain is also
// VPN-protected on Android. The dial must fail (unreachable port) but it must
// have gone through the parent's dialer — recorded via its Control hook.
func TestJumpRecursionInheritsParentDialer(t *testing.T) {
	var mu sync.Mutex
	var controlled []string
	parent := SshConfig{
		Jump: "--ssh-addr 127.0.0.1:1 --ssh-username u --ssh-password p",
		Dialer: &net.Dialer{
			Timeout: 5 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				mu.Lock()
				controlled = append(controlled, network+"|"+address)
				mu.Unlock()
				return nil
			},
		},
	}
	if _, err := DialSshRemote(context.Background(), &parent, nil); err == nil {
		t.Fatal("expected the dial to the unreachable jump host to fail")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(controlled) == 0 {
		t.Fatal("first local hop of the jump chain did not use the parent's dialer")
	}
	// the network may be "tcp" or its AF-specific form ("tcp4" here)
	if got := controlled[0]; got != "tcp|127.0.0.1:1" && got != "tcp4|127.0.0.1:1" {
		t.Fatalf("parent dialer saw %v, want (tcp|tcp4)|127.0.0.1:1", controlled)
	}
}

// TestGetBastionInheritsParentDialer covers the alias/ProxyJump resolution
// path: the configs synthesized by resolveProxyJumpChain come from GetBastion,
// which must inherit the parent's Dialer for the same first-local-hop
// protection reason.
func TestGetBastionInheritsParentDialer(t *testing.T) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	conf := GetBastion("sship-inheritance-test-alias", SshConfig{Dialer: d})
	if conf.Dialer != d {
		t.Fatal("GetBastion must inherit the parent config's Dialer")
	}
	// and a parent without a dialer must not synthesize one
	conf = GetBastion("sship-inheritance-test-alias", SshConfig{})
	if conf.Dialer != nil {
		t.Fatal("GetBastion must not invent a Dialer when the parent has none")
	}
}
