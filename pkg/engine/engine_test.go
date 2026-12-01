package engine

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

func TestPrepareFailuresClassify(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"unreachable", Config{SSH: ssh.SshConfig{Addr: "127.0.0.1:1", User: "u", Password: "p"}, Port: 56788, MTU: 1500}},
		{"bad mode", Config{SSH: ssh.SshConfig{Addr: "127.0.0.1:1", User: "u", Password: "p"}, Mode: "bogus", Port: 56788}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := New()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := e.Prepare(ctx, c.cfg, nil)
			if err == nil {
				t.Fatalf("%s: expected error", c.name)
			}
			if e.DnsServers() != nil {
				t.Fatalf("%s: DnsServers must stay nil on failed Prepare", c.name)
			}
		})
	}
}

func TestStartRejectsBeforePrepare(t *testing.T) {
	e := New()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if err := e.Start(a); err == nil {
		t.Fatal("Start before Prepare must fail")
	}
}

func TestRunThroughDoneChannelTerminates(t *testing.T) {
	// full Prepare path needs a live SSH server: covered by the e2e suite;
	// here we assert the Done() contract once started — via the e2e-tagged
	// test below on CI/local docker.
	t.Skip("see TestEngineE2E in engine_e2e_test.go (build tag e2e)")
}

// TestEngineDirectDialReturnsNativeUDPConn pins the engine's direct (PAC
// DIRECT) dialer to a real *net.UDPConn for "udp" dials: the UDP direct path
// relies on native datagram semantics — a wrapped conn would silently get
// the tunnel's length-prefix stream framing (see netstack.DirectDialer).
func TestEngineDirectDialReturnsNativeUDPConn(t *testing.T) {
	// no protector (CLI): the engine must keep the forwarders' default
	// direct dialing, i.e. hand out a nil DirectDialer
	if dd := protectedDirectDialer(nil); dd != nil {
		t.Fatal("nil protector must yield a nil DirectDialer (CLI default dialing)")
	}

	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	dd := protectedDirectDialer(&nopProtector{})
	conn, err := dd("udp", target.LocalAddr().String())
	if err != nil {
		t.Fatalf("direct udp dial: %v", err)
	}
	defer conn.Close()
	if _, ok := conn.(*net.UDPConn); !ok {
		t.Fatalf("engine directDial must return *net.UDPConn for udp, got %T", conn)
	}
	// and TCP dials stay real TCP conns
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
	tcp, err := dd("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("direct tcp dial: %v", err)
	}
	defer tcp.Close()
	if _, ok := tcp.(*net.TCPConn); !ok {
		t.Fatalf("engine directDial must return *net.TCPConn for tcp, got %T", tcp)
	}
}

type nopProtector struct{}

func (nopProtector) Protect(int) error { return nil }

// TestNewRouterModes verifies the single construction point for routers:
// default/global tunnels everything, pac consults the PAC file, and a bad
// PAC path fails (Prepare surfaces the error before any TUN work).
func TestNewRouterModes(t *testing.T) {
	r, err := NewRouter("", "")
	if err != nil {
		t.Fatal(err)
	}
	if direct, err := r.Route("1.2.3.4:80"); direct || err != nil {
		t.Fatalf("global router must tunnel, got direct=%v err=%v", direct, err)
	}
	if direct, err := r.Route("example.com:443"); direct || err != nil {
		t.Fatalf("global router must tunnel, got direct=%v err=%v", direct, err)
	}

	pac := filepath.Join(t.TempDir(), "proxy.pac")
	pacContent := `function FindProxyForURL(url, host) {
  if (shExpMatch(host, "*.internal.example.com")) return "DIRECT";
  return "PROXY proxy.example.com:8080";
}`
	if err := os.WriteFile(pac, []byte(pacContent), 0o644); err != nil {
		t.Fatal(err)
	}
	pr, err := NewRouter("pac", pac)
	if err != nil {
		t.Fatal(err)
	}
	if direct, err := pr.Route("gitlab.internal.example.com:80"); !direct || err != nil {
		t.Fatalf("PAC DIRECT must dial direct, got direct=%v err=%v", direct, err)
	}
	if direct, err := pr.Route("www.google.com:80"); direct || err != nil {
		t.Fatalf("PAC PROXY must tunnel, got direct=%v err=%v", direct, err)
	}

	if _, err := NewRouter("pac", filepath.Join(t.TempDir(), "missing.pac")); err == nil {
		t.Fatal("missing PAC must fail")
	}
}
