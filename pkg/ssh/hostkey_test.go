package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestHostKeyVerification(t *testing.T) {
	serverA := newHostKeyTestServer(t)
	serverB := newHostKeyTestServer(t)

	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, knownHostsPath, serverA.addr, serverA.publicKey)

	t.Run("present and matching key passes", func(t *testing.T) {
		client, err := DialSshRemote(context.Background(), &SshConfig{
			Addr: serverA.addr, User: "test", Password: "secret", KnownHostsPath: knownHostsPath,
		}, nil)
		if err != nil {
			t.Fatalf("dial with matching known_hosts key: %v", err)
		}
		_ = client.Close()
	})

	t.Run("present but mismatched key fails", func(t *testing.T) {
		mismatchPath := filepath.Join(t.TempDir(), "known_hosts")
		// Pin server B's address to server A's different host key.
		writeKnownHosts(t, mismatchPath, serverB.addr, serverA.publicKey)
		client, err := DialSshRemote(context.Background(), &SshConfig{
			Addr: serverB.addr, User: "test", Password: "secret", KnownHostsPath: mismatchPath,
		}, nil)
		if client != nil {
			_ = client.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "knownhosts:") {
			t.Fatalf("mismatched host key error = %v, want a knownhosts mismatch", err)
		}
	})

	t.Run("absent host accepts and warns with fingerprint", func(t *testing.T) {
		unknownPath := filepath.Join(t.TempDir(), "known_hosts")
		writeKnownHosts(t, unknownPath, "unrelated.example:22", serverA.publicKey)
		var logs bytes.Buffer
		previousOutput := log.StandardLogger().Out
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(previousOutput) })

		client, err := DialSshRemote(context.Background(), &SshConfig{
			Addr: serverB.addr, User: "test", Password: "secret", KnownHostsPath: unknownPath,
		}, nil)
		if err != nil {
			t.Fatalf("dial with unknown host: %v", err)
		}
		_ = client.Close()
		warning := logs.String()
		fingerprint := gossh.FingerprintSHA256(serverB.publicKey)
		if !strings.Contains(warning, "level=warning") || !strings.Contains(warning, fingerprint) ||
			!strings.Contains(warning, "ssh-keyscan") {
			t.Fatalf("unknown-host warning = %q, want warning with %q and ssh-keyscan guidance", warning, fingerprint)
		}
	})

	t.Run("insecure skip accepts mismatched key", func(t *testing.T) {
		mismatchPath := filepath.Join(t.TempDir(), "known_hosts")
		writeKnownHosts(t, mismatchPath, serverB.addr, serverA.publicKey)
		client, err := DialSshRemote(context.Background(), &SshConfig{
			Addr: serverB.addr, User: "test", Password: "secret", KnownHostsPath: mismatchPath,
			InsecureSkipHostKeyCheck: true,
		}, nil)
		if err != nil {
			t.Fatalf("dial with insecure skip: %v", err)
		}
		_ = client.Close()
	})
}

func TestHostKeyVerificationUsesAliasIdentity(t *testing.T) {
	server := newHostKeyTestServer(t)
	wrongKeyServer := newHostKeyTestServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatalf("create SSH config directory: %v", err)
	}
	_, port, err := net.SplitHostPort(server.addr)
	if err != nil {
		t.Fatalf("split test server address: %v", err)
	}
	config := fmt.Sprintf("Host prod\n  Hostname 127.0.0.1\n  Port %s\n  User test\n", port)
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(config), 0o600); err != nil {
		t.Fatalf("write SSH config: %v", err)
	}
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, knownHostsPath, net.JoinHostPort("prod", port), wrongKeyServer.publicKey)

	client, err := DialSshRemote(context.Background(), &SshConfig{
		ConfigAlias: "prod", Password: "secret", KnownHostsPath: knownHostsPath,
	}, nil)
	if client != nil {
		_ = client.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "knownhosts:") {
		t.Fatalf("alias-pinned mismatched host key error = %v, want a knownhosts mismatch", err)
	}
}

func TestHostKeyVerificationUsesProxyJumpAliasIdentity(t *testing.T) {
	bastion := newHostKeyTestServer(t)
	target := newHostKeyTestServer(t)
	wrongKeyServer := newHostKeyTestServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatalf("create SSH config directory: %v", err)
	}
	_, bastionPort, err := net.SplitHostPort(bastion.addr)
	if err != nil {
		t.Fatalf("split bastion address: %v", err)
	}
	_, targetPort, err := net.SplitHostPort(target.addr)
	if err != nil {
		t.Fatalf("split target address: %v", err)
	}
	config := fmt.Sprintf(`Host prod
  Hostname 127.0.0.1
  Port %s
  User test
  ProxyJump jump
Host jump
  Hostname 127.0.0.1
  Port %s
  User test
`, targetPort, bastionPort)
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(config), 0o600); err != nil {
		t.Fatalf("write SSH config: %v", err)
	}
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, knownHostsPath, net.JoinHostPort("jump", bastionPort), bastion.publicKey)
	f, err := os.OpenFile(knownHostsPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open known_hosts for target pin: %v", err)
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(net.JoinHostPort("prod", targetPort))}, wrongKeyServer.publicKey)
	if _, err = fmt.Fprintln(f, line); err != nil {
		_ = f.Close()
		t.Fatalf("append target known_hosts pin: %v", err)
	}
	if err = f.Close(); err != nil {
		t.Fatalf("close known_hosts: %v", err)
	}

	client, err := DialSshRemote(context.Background(), &SshConfig{
		ConfigAlias: "prod", Password: "secret", KnownHostsPath: knownHostsPath,
	}, nil)
	if client != nil {
		_ = client.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "knownhosts:") {
		t.Fatalf("ProxyJump alias-pinned mismatched host key error = %v, want a knownhosts mismatch", err)
	}
}

func TestExpandHomePathNativeWindowsSeparator(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got := expandHomePath(`~\.ssh\known_hosts`)
	want := filepath.Join(home, ".ssh", "known_hosts")
	if got != want {
		t.Fatalf("expandHomePath native Windows path = %q, want %q", got, want)
	}
}

func writeKnownHosts(t *testing.T, path, addr string, key gossh.PublicKey) {
	t.Helper()
	line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
}

type hostKeyTestServer struct {
	addr      string
	publicKey gossh.PublicKey
}

func newHostKeyTestServer(t *testing.T) hostKeyTestServer {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatalf("create host signer: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for test SSH server: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	config := &gossh.ServerConfig{
		PasswordCallback: func(conn gossh.ConnMetadata, password []byte) (*gossh.Permissions, error) {
			if conn.User() == "test" && string(password) == "secret" {
				return nil, nil
			}
			return nil, fmt.Errorf("invalid test credentials")
		},
	}
	config.AddHostKey(signer)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go serveHostKeyTestConn(conn, config)
		}
	}()
	return hostKeyTestServer{addr: listener.Addr().String(), publicKey: signer.PublicKey()}
}

func serveHostKeyTestConn(conn net.Conn, config *gossh.ServerConfig) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	serverConn, channels, requests, err := gossh.NewServerConn(conn, config)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer serverConn.Close()
	go gossh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "direct-tcpip" {
			_ = newChannel.Reject(gossh.UnknownChannelType, "test server accepts only direct-tcpip channels")
			continue
		}
		var request struct {
			DestinationHost string
			DestinationPort uint32
			OriginHost      string
			OriginPort      uint32
		}
		if err := gossh.Unmarshal(newChannel.ExtraData(), &request); err != nil {
			_ = newChannel.Reject(gossh.ConnectionFailed, "invalid direct-tcpip request")
			continue
		}
		target, err := net.DialTimeout("tcp", net.JoinHostPort(request.DestinationHost, fmt.Sprint(request.DestinationPort)), 5*time.Second)
		if err != nil {
			_ = newChannel.Reject(gossh.ConnectionFailed, "test target is unavailable")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			_ = target.Close()
			continue
		}
		go gossh.DiscardRequests(requests)
		go func() {
			defer channel.Close()
			defer target.Close()
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(target, channel)
				close(done)
			}()
			_, _ = io.Copy(channel, target)
			<-done
		}()
	}
}
