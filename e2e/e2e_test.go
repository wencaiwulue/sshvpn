//go:build e2e

package e2e

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"github.com/hashicorp/yamux"
	"github.com/wencaiwulue/sshvpn/pkg/netstack"
	sshvpnssh "github.com/wencaiwulue/sshvpn/pkg/ssh"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

const (
	sshAddr   = "127.0.0.1:2223" // host port published by e2e/docker-compose.yml
	vpnAddr   = "127.0.0.1:56788"
	dockerDNS = "127.0.0.11" // docker's embedded resolver, skip it when parsing
)

func TestTunnelTCPFlowThroughRealSshd(t *testing.T) {
	cfg := &gossh.ClientConfig{
		User:            "root",
		Auth:            []gossh.AuthMethod{gossh.Password("testpassword")},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}

	// sshd is started in the background of the container entrypoint, so the
	// first dials may hit connection-refused while it warms up.
	var client *gossh.Client
	deadline := time.Now().Add(15 * time.Second)
	for {
		var err error
		client, err = gossh.Dial("tcp", sshAddr, cfg)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ssh dial (is `make test-e2e` up?): %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	defer client.Close()

	// wait for sshvpn server inside the container to be up
	var session *yamux.Session
	for i := 0; i < 50; i++ {
		conn, derr := client.Dial("tcp", vpnAddr)
		if derr == nil {
			var yerr error
			session, yerr = yamux.Client(conn, nil)
			if yerr == nil {
				break
			}
			session = nil
			_ = conn.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
	if session == nil {
		t.Fatal("could not reach sshvpn server through sshd")
	}
	defer session.Close()

	stream, err := session.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()

	// target is the httpbin service, resolvable only inside the docker
	// network; proxy info carries an IP, so resolve it from the remote side:
	ip := resolveService(t, client, "httpbin")
	id := stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(ip.To4()),
		LocalPort:     80,
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4()),
		RemotePort:    12345,
	}

	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, id); err != nil {
		t.Fatal(err)
	}
	req := "GET /get HTTP/1.1\r\nHost: httpbin\r\nConnection: close\r\n\r\n"
	if _, err := stream.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(buf) == 0 || string(buf[:8]) != "HTTP/1.1" {
		t.Fatalf("unexpected response head: %q", firstN(buf, 32))
	}
}

// resolveService resolves a docker-compose service name to an IP by running
// the lookup inside the sshd container. Tries getent (musl) first, then
// busybox nslookup.
func resolveService(t *testing.T, client *gossh.Client, name string) net.IP {
	if out, _, err := sshvpnssh.RemoteRun(client, "getent hosts "+name+" | awk '{print $1}'", nil); err == nil {
		if ip := net.ParseIP(strings.TrimSpace(string(out))); ip != nil {
			return ip
		}
	}
	out, _, err := sshvpnssh.RemoteRun(client, "nslookup "+name, nil)
	if err != nil {
		t.Fatalf("resolve %s: %v", name, err)
	}
	for _, tok := range strings.Fields(string(out)) {
		tok = strings.Trim(tok, ":")
		if ip := net.ParseIP(tok); ip != nil && !ip.Equal(net.ParseIP(dockerDNS)) {
			return ip
		}
	}
	t.Fatalf("unresolved %s ip: %q", name, string(out))
	return nil
}

func firstN(b []byte, n int) string {
	if len(b) < n {
		n = len(b)
	}
	return string(b[:n])
}
