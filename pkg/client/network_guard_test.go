package client

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/miekg/dns"
)

func TestDNSGuardRestoreIsIdempotent(t *testing.T) {
	oldAppend, oldRemove := appendDNS, removeDNS
	t.Cleanup(func() { appendDNS, removeDNS = oldAppend, oldRemove })
	want := errors.New("restore failed")
	appends, removes := 0, 0
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		appends++
		return nil
	}
	removeDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		removes++
		return want
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if err != nil {
		t.Fatal(err)
	}
	firstRestore := guard.Restore()
	secondRestore := guard.Restore()
	if !errors.Is(firstRestore, want) || !errors.Is(secondRestore, want) {
		t.Fatalf("Restore results = %v, %v; want %v", firstRestore, secondRestore, want)
	}
	if appends != 1 || removes != 1 {
		t.Fatalf("Append/Remove calls = %d/%d, want 1/1", appends, removes)
	}
}

func TestDNSGuardAppendFailureDoesNotRestore(t *testing.T) {
	oldAppend, oldRemove := appendDNS, removeDNS
	t.Cleanup(func() { appendDNS, removeDNS = oldAppend, oldRemove })
	want := errors.New("append failed")
	removes := 0
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { return want }
	removeDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		removes++
		return nil
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if guard != nil || !errors.Is(err, want) {
		t.Fatalf("newDNSGuard = %v, %v; want nil, append error", guard, err)
	}
	if removes != 0 {
		t.Fatalf("Remove called %d times after failed Append", removes)
	}
}
