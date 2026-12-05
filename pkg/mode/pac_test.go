package mode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const pacContent = `function FindProxyForURL(url, host) {
  if (shExpMatch(host, "*.internal.example.com")) return "DIRECT";
  if (isInNet(host, "10.0.0.0", "255.0.0.0")) return "DIRECT";
  return "PROXY proxy.example.com:8080; PROXY backup.example.com:8080; DIRECT";
}
`

func writePAC(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "proxy.pac")
	if err := os.WriteFile(p, []byte(pacContent), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecide(t *testing.T) {
	p, err := Load(context.Background(), writePAC(t))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		host   string
		direct bool
	}{
		{"gitlab.internal.example.com", true},
		{"10.1.2.3", true},
		{"www.google.com", false},
	}
	for _, c := range cases {
		got, err := p.Decide(c.host)
		if err != nil {
			t.Fatalf("Decide(%s): %v", c.host, err)
		}
		if got != c.direct {
			t.Errorf("Decide(%s) = %v, want %v", c.host, got, c.direct)
		}
	}
}

func TestMultipleProxiesTakesFirst(t *testing.T) {
	// fallthrough case returns "PROXY a; PROXY b; DIRECT" — first entry wins → tunnel
	p, err := Load(context.Background(), writePAC(t))
	if err != nil {
		t.Fatal(err)
	}
	direct, err := p.Decide("example.org")
	if err != nil {
		t.Fatal(err)
	}
	if direct {
		t.Error("expected tunnel (first entry is PROXY)")
	}
}

func TestLoadMissingFileFails(t *testing.T) {
	if _, err := Load(context.Background(), filepath.Join(t.TempDir(), "nope.pac")); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestConcurrentDecide(t *testing.T) {
	p, err := Load(context.Background(), writePAC(t))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			for j := 0; j < 100; j++ {
				_, _ = p.Decide("www.google.com")
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func TestLoadURLHonorsContext(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := Load(ctx, server.URL)
		result <- err
	}()
	<-started
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Load = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Load did not stop after context cancellation")
	}
}

func TestLoadURLUsesThirtySecondClientTimeout(t *testing.T) {
	old := pacHTTPClient
	t.Cleanup(func() { pacHTTPClient = old })
	pacHTTPClient = &http.Client{Timeout: 20 * time.Millisecond}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	if _, err := Load(context.Background(), server.URL); err == nil {
		t.Fatal("expected HTTP client timeout")
	}
	if got := pacHTTPClient.Timeout; got != 20*time.Millisecond {
		t.Fatalf("test client timeout = %v", got)
	}
	if pacHTTPTimeout != 30*time.Second {
		t.Fatalf("production PAC timeout = %v, want 30s", pacHTTPTimeout)
	}
}

func TestBuiltInPAC(t *testing.T) {
	p, err := Load(context.Background(), "")
	if err != nil {
		t.Fatalf("built-in PAC failed to load: %v", err)
	}
	cases := []struct {
		host   string
		direct bool
	}{
		{"192.168.1.100", true},   // private LAN → direct
		{"10.0.0.5", true},        // RFC1918 → direct
		{"127.0.0.1", true},       // loopback → direct
		{"8.8.8.8", false},        // public DNS → tunnel
		{"www.google.com", false}, // domain (not a local plain host) → tunnel
	}
	for _, c := range cases {
		got, err := p.Decide(c.host)
		if err != nil {
			t.Fatalf("Decide(%s): %v", c.host, err)
		}
		if got != c.direct {
			t.Errorf("built-in PAC Decide(%s) = %v, want %v", c.host, got, c.direct)
		}
	}
}
