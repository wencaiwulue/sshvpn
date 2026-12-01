//go:build linux || darwin

package tun

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// A pipe is deliberately not a TUN, forcing the platform constructor to fail
// after Kotlin's notional detach. The consumed original fd must already be
// closed; callers must never need (or be allowed) to close it a second time.
func TestNewFileConnClosesConsumedFDOnConstructorFailure(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	fd := int(r.Fd())
	defer r.Close()

	conn, err := NewFileConn(fd, 1500)
	if err == nil {
		conn.Close()
		t.Fatal("expected a pipe to fail TUN construction")
	}
	var stat syscall.Stat_t
	if statErr := syscall.Fstat(fd, &stat); !errors.Is(statErr, syscall.EBADF) {
		t.Fatalf("consumed fd %d remains open after constructor failure: %v", fd, statErr)
	}
}
