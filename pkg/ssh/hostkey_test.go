package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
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
	for channel := range channels {
		_ = channel.Reject(gossh.UnknownChannelType, "test server accepts no channels")
	}
}
