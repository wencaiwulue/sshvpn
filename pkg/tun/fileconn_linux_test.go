//go:build linux

package tun

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/device"
)

// This source assertion complements behavioral tests: an ordinary pipe is not
// a TUN, so constructor failure cannot observe the packet-format difference.
// Pin our small raw-IP adapter to the reference constructor's explicit nopi=true.
func TestAndroidFileConnMatchesPinnedNoPISemantics(t *testing.T) {
	if _, err := NewFileConn(-1, 1500); err == nil {
		t.Fatal("expected error for fd -1 on linux/android path")
	}

	moduleRoot := filepath.Join(os.Getenv("HOME"), "go", "pkg", "mod", "golang.zx2c4.com",
		"wireguard@v0.0.0-20220920152132-bb719d3a6e2c")
	source, err := os.ReadFile(filepath.Join(moduleRoot, "tun", "tun_linux.go"))
	if err != nil {
		t.Skipf("pinned wireguard-go source is unavailable: %v", err)
	}
	text := string(source)
	start := strings.Index(text, "func CreateUnmonitoredTUNFromFD(")
	if start < 0 {
		t.Fatal("CreateUnmonitoredTUNFromFD not found in pinned wireguard-go")
	}
	end := strings.Index(text[start+1:], "\nfunc ")
	constructor := text[start:]
	if end >= 0 {
		constructor = text[start : start+1+end]
	}
	if !strings.Contains(constructor, "nopi:    true") {
		t.Fatal("pinned CreateUnmonitoredTUNFromFD no longer explicitly sets nopi=true")
	}
}

// Exercise the actual adapter I/O with the same offset used by tunConn. PI
// implementations would add four bytes on Write and discard four on Read.
func TestNoPIFileDeviceUsesRawIPAtTransportOffset(t *testing.T) {
	offset := device.MessageTransportHeaderSize
	payload := []byte{0x45, 0, 0, 20, 1, 2, 3, 4}

	readSide, writeSide, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	writer := &noPIFileDevice{tunFile: writeSide}
	framed := make([]byte, offset+len(payload))
	copy(framed[offset:], payload)
	if n, err := writer.Write(framed, offset); err != nil || n != len(payload) {
		t.Fatalf("raw Write() = %d, %v; want %d, nil", n, err, len(payload))
	}
	got := make([]byte, len(payload)+4)
	n, err := readSide.Read(got)
	if err != nil || !bytes.Equal(got[:n], payload) {
		t.Fatalf("wire bytes = %v, %v; want raw IP %v", got[:n], err, payload)
	}
	readSide.Close()
	writeSide.Close()

	readSide, writeSide, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readSide.Close()
	defer writeSide.Close()
	reader := &noPIFileDevice{tunFile: readSide}
	if _, err := writeSide.Write(payload); err != nil {
		t.Fatal(err)
	}
	got = make([]byte, offset+len(payload)+4)
	n, err = reader.Read(got, offset)
	if err != nil || n != len(payload) || !bytes.Equal(got[offset:offset+n], payload) {
		t.Fatalf("raw Read() = %d, %v, bytes %v; want %d, nil, %v", n, err, got[:offset+n], len(payload), payload)
	}
}
