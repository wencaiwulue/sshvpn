//go:build linux || darwin

package tun

import (
	"errors"
	"runtime"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func rawPipe(t *testing.T) (readFD, writeFD int) {
	t.Helper()
	fds := []int{0, 0}
	if err := unix.Pipe(fds); err != nil {
		t.Fatal(err)
	}
	return fds[0], fds[1]
}

// A raw pipe deliberately is not a TUN, forcing constructor failure after the
// notional Kotlin detach. The consumed original fd must already be closed.
func TestNewFileConnClosesConsumedFDOnConstructorFailure(t *testing.T) {
	r, w := rawPipe(t)
	defer unix.Close(w)
	conn, err := NewFileConn(r, 1500)
	if err == nil {
		conn.Close()
		t.Fatal("expected a pipe to fail TUN construction")
	}
	var stat syscall.Stat_t
	if statErr := syscall.Fstat(r, &stat); !errors.Is(statErr, syscall.EBADF) {
		t.Fatalf("consumed fd %d remains open after constructor failure: %v", r, statErr)
	}
}

// Reuse the exact descriptor number after constructor failure and force GC. A
// finalizer left armed by the TUN constructor would close this replacement.
func TestNewFileConnFailureDoesNotCloseReusedFDFromFinalizer(t *testing.T) {
	r, w := rawPipe(t)
	defer unix.Close(w)
	if conn, err := NewFileConn(r, 1500); err == nil {
		conn.Close()
		t.Fatal("expected a pipe to fail TUN construction")
	}

	replacement, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(replacement)
	if replacement != r {
		t.Fatalf("replacement fd = %d, want reused fd %d", replacement, r)
	}
	for i := 0; i < 3; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(replacement, &stat); err != nil {
		t.Fatalf("finalizer closed reused fd %d: %v", replacement, err)
	}
}
