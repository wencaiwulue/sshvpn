//go:build e2e

package engine

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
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
	info, err := e.Prepare(ctx, cfg, nil)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer func() { _ = e.Close() }()
	if len(info.DNSServers) == 0 {
		t.Fatal("no DNS servers from remote resolv.conf")
	}

	// a fake TUN: net.Pipe bytes are parsed as IP packets by gVisor and
	// discarded as garbage — the point is that the stack runs and Done()
	// fires on Close.
	a, b := net.Pipe()
	defer b.Close()
	if err := e.Start(Runtime{TUN: a}); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-e.Done():
		t.Fatalf("engine exited early: %v", e.Wait())
	case <-time.After(300 * time.Millisecond):
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock Done")
	}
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
	if _, err := e.Prepare(ctx, cfg, nil); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer func() { _ = e.Close() }()

	_, err := e.Prepare(ctx, cfg, nil)
	if !errors.Is(err, ErrAlreadyPrepared) {
		t.Fatalf("second Prepare error = %v, want ErrAlreadyPrepared", err)
	}

	// The rejected call must leave the original engine usable.
	a, b := net.Pipe()
	defer b.Close()
	if err := e.Start(Runtime{TUN: a}); err != nil {
		t.Fatalf("start after rejected Prepare: %v", err)
	}
	select {
	case <-e.Done():
		t.Fatalf("engine exited after rejected Prepare: %v", e.Wait())
	case <-time.After(300 * time.Millisecond):
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock Done")
	}
}

// TestEngineLinkClosedFiresDoneE2E is the I1 regression against the real
// stack: the TUN conn dies while the SSH tunnel is alive and Close is never
// called — Done must fire with "link closed" instead of blocking forever.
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
	if _, err := e.Prepare(ctx, cfg, nil); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer func() { _ = e.Close() }()

	conn := newDeadConn()
	if err := e.Start(Runtime{TUN: conn}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close tun conn: %v", err)
	}
	select {
	case <-e.Done():
		if err := e.Wait(); err == nil || !strings.Contains(err.Error(), "link closed") {
			t.Fatalf("Done must report link closed, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not fire after the TUN link died while the session was open")
	}
}
