package engine

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	logtest "github.com/sirupsen/logrus/hooks/test"
)

type fakeProtector struct {
	fds []int
}

func (f *fakeProtector) Protect(fd int) error {
	f.fds = append(f.fds, fd)
	return nil
}

func TestProtectedDialerProtectsEverySocket(t *testing.T) {
	fp := &fakeProtector{}
	d := NewProtectedDialer(fp)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, _ := ln.Accept()
		if c != nil {
			c.Close()
		}
	}()

	conn, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if len(fp.fds) == 0 {
		t.Fatal("protect was never called for the dialed socket")
	}
	// a second dial must protect a second fd
	conn2, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn2.Close()
	if len(fp.fds) < 2 {
		t.Fatalf("expected >=2 protected fds, got %d", len(fp.fds))
	}
}

type failingProtector struct{}

func (failingProtector) Protect(int) error { return errors.New("protect failed") }

func TestFailingProtectorStillDials(t *testing.T) {
	protectFailureLog.Lock()
	protectFailureLog.last = time.Time{}
	protectFailureLog.Unlock()
	defer func() {
		protectFailureLog.Lock()
		protectFailureLog.last = time.Time{}
		protectFailureLog.Unlock()
	}()
	hook := logtest.NewGlobal()
	defer hook.Reset()
	d := NewProtectedDialer(failingProtector{})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for i := 0; i < 2; i++ {
			c, _ := ln.Accept()
			if c != nil {
				c.Close()
			}
		}
	}()

	for i := 0; i < 2; i++ {
		conn, err := d.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("dial %d with failing protector: %v", i+1, err)
		}
		conn.Close()
	}
	var protectLogs int
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, "protect") {
			protectLogs++
		}
	}
	if protectLogs != 1 {
		t.Fatalf("protect failure logs = %d, want 1 (rate limited to one per minute)", protectLogs)
	}
}

func TestDistinctFdsProtected(t *testing.T) {
	fp := &fakeProtector{}
	d := NewProtectedDialer(fp)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for i := 0; i < 2; i++ {
			c, _ := ln.Accept()
			if c != nil {
				c.Close()
			}
		}
	}()

	conn1, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	conn2, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	if len(fp.fds) != 2 {
		t.Fatalf("protected fds = %v, want two calls", fp.fds)
	}
	if fp.fds[0] == fp.fds[1] {
		t.Fatalf("two simultaneously open dials used the same protected fd %d", fp.fds[0])
	}
}

func TestNilProtectorDialsNormally(t *testing.T) {
	d := NewProtectedDialer(nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, _ := ln.Accept()
		if c != nil {
			c.Close()
		}
	}()
	conn, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
