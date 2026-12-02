package ssh

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Compile-time check: SshConfig carries an injectable *net.Dialer.
var _ = func() bool {
	c := SshConfig{}
	var d *net.Dialer
	c.Dialer = d
	return true
}()

// TestSshConfigDialerIsUsed proves that a non-nil SshConfig.Dialer is used for
// the primary TCP dial instead of the package default net.Dialer.
//
// Strategy: the injected dialer's Control hook records its invocation and
// returns a marker error. DialSshRemote must fail with that marker in the
// returned error: dial.go wraps the dial error with %w, so a marker surfacing
// in the message proves the dial stage ran through the injected dialer (the
// default net.Dialer has no Control hook and cannot produce the marker).
// The channel recorder additionally proves Control itself executed.
func TestSshConfigDialerIsUsed(t *testing.T) {
	controlRan := make(chan struct{}, 1)
	marker := errors.New("injected dialer reached")
	conf := &SshConfig{
		Addr:     "203.0.113.1:22", // TEST-NET-3, never routed; Control aborts first
		Password: "test-password",  // pass GetAuth without touching key files
		Dialer: &net.Dialer{
			Timeout: 5 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				select {
				case controlRan <- struct{}{}:
				default:
				}
				return marker
			},
		},
	}

	_, err := DialSshRemote(context.Background(), conf, nil)
	if err == nil {
		t.Fatal("expected error from the injected dialer")
	}
	if !errors.Is(err, marker) {
		t.Fatalf("error does not wrap the injected dialer's marker: %v", err)
	}
	if !strings.Contains(err.Error(), "injected dialer reached") {
		t.Fatalf("error message lost the marker: %v", err)
	}
	if !errors.Is(err, ErrSSHConnect) {
		t.Fatalf("error is not classified as an SSH connect failure: %v", err)
	}
	select {
	case <-controlRan:
	default:
		t.Fatal("injected dialer's Control hook was never invoked")
	}
}
