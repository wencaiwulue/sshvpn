//go:build e2e

package engine

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// TestEngineE2E drives the full engine lifecycle against the same compose
// stack as e2e/e2e_test.go (`make test-e2e`): sshd at 127.0.0.1:2223
// (root/testpassword) with the sship server on loopback port 56788.
func TestEngineE2E(t *testing.T) {
	e := New()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cfg := Config{
		SSH:  ssh.SshConfig{Addr: "127.0.0.1:2223", User: "root", Password: "testpassword"},
		Port: 56788,
		MTU:  1500,
	}
	if err := e.Prepare(ctx, cfg, nil); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer e.Close()
	if len(e.DnsServers()) == 0 {
		t.Fatal("no DNS servers from remote resolv.conf")
	}

	// a fake TUN: net.Pipe bytes are parsed as IP packets by gVisor and
	// discarded as garbage — the point is that the stack runs and Done()
	// fires on Stop.
	a, b := net.Pipe()
	defer b.Close()
	if err := e.Start(a); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case err := <-e.Done():
		t.Fatalf("engine exited early: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	e.Stop()
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not unblock Done")
	}
	_ = a.Close()
}
