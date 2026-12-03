//go:build e2e

package engine

import (
	"context"
	"errors"
	"net"
	"path/filepath"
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
		SSH: ssh.SshConfig{
			Addr: "127.0.0.1:2223", User: "root", Password: "testpassword",
			KnownHostsPath: filepath.Join(t.TempDir(), "known_hosts"),
		},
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

func TestPrepareAfterSuccessfulPrepare(t *testing.T) {
	e := New()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg := Config{
		SSH: ssh.SshConfig{
			Addr: "127.0.0.1:2223", User: "root", Password: "testpassword",
			KnownHostsPath: filepath.Join(t.TempDir(), "known_hosts"),
		},
		Port: 56788,
		MTU:  1500,
	}
	if err := e.Prepare(ctx, cfg, nil); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer e.Close()

	err := e.Prepare(ctx, cfg, nil)
	if !errors.Is(err, ErrAlreadyPrepared) {
		t.Fatalf("second Prepare error = %v, want ErrAlreadyPrepared", err)
	}
	select {
	case <-e.session.CloseChan():
		t.Fatal("rejected Prepare closed the first session")
	default:
	}

	// The rejected call must leave the original engine usable.
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if err := e.Start(a); err != nil {
		t.Fatalf("start after rejected Prepare: %v", err)
	}
	select {
	case err := <-e.Done():
		t.Fatalf("engine exited after rejected Prepare: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	e.Stop()
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not unblock Done")
	}
}

// TestEngineLinkClosedFiresDoneE2E is the I1 regression against the real
// stack: the TUN conn dies (the deadConn read fails once closed) while the
// SSH tunnel is alive and Stop is never called — Done must fire with "link
// closed" instead of blocking on session.CloseChan forever.
func TestEngineLinkClosedFiresDoneE2E(t *testing.T) {
	e := New()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cfg := Config{
		SSH: ssh.SshConfig{
			Addr: "127.0.0.1:2223", User: "root", Password: "testpassword",
			KnownHostsPath: filepath.Join(t.TempDir(), "known_hosts"),
		},
		Port: 56788,
		MTU:  1500,
	}
	if err := e.Prepare(ctx, cfg, nil); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer e.Close()

	// deadConn: the read pump blocks until Close, then fails with the run
	// context still live — exactly the revoked-VpnService-fd scenario.
	conn := newDeadConn()
	if err := e.Start(conn); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close tun conn: %v", err)
	}
	select {
	case err := <-e.Done():
		if err == nil || err.Error() != "link closed" {
			t.Fatalf("Done must report link closed, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not fire after the TUN link died while the session was open")
	}
}
