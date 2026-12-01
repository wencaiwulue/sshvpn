package engine

import (
	"net"
	"testing"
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
	go func() { c, _ := ln.Accept(); if c != nil { c.Close() } }()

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

func TestNilProtectorDialsNormally(t *testing.T) {
	d := NewProtectedDialer(nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { c, _ := ln.Accept(); if c != nil { c.Close() } }()
	conn, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
