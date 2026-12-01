//go:build linux

package tun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This source assertion complements the invalid-fd behavioral test: an ordinary
// pipe is not a TUN, so the test cannot observe the packet-format difference.
// Pin the constructor choice to the dependency source's explicit nopi=true.
func TestAndroidFileConnUsesNoPIConstructor(t *testing.T) {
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
