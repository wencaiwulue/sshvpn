package netstack

import (
	"bytes"
	"io"
	"net"
	"testing"

	"github.com/hashicorp/yamux"
)

func TestServeTunnelAcceptsStreams(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()

	client, err := yamux.Client(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	server, err := ServeTunnel(s)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	stream, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("ping through yamux")
	if _, err := stream.Write(msg); err != nil {
		t.Fatal(err)
	}

	accepted, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(accepted, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Errorf("got %q, want %q", got, msg)
	}
}

func TestTunnelClosePropagates(t *testing.T) {
	c, s := net.Pipe()
	client, err := yamux.Client(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := ServeTunnel(s)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Close() // simulate SSH connection death
	// server side accept must eventually fail
	for i := 0; i < 100; i++ {
		if _, err := server.Accept(); err != nil {
			return // pass: close propagated
		}
	}
	t.Fatal("server.Accept never failed after client close")
}
