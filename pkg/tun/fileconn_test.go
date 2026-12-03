package tun

import (
	"testing"
)

func TestNewFileConnRejectsInvalidFD(t *testing.T) {
	if _, err := NewFileConn(-1, 1500); err == nil {
		t.Fatal("expected error for fd -1")
	}
}
