package serverinstall

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"
)

func TestEnsureAlreadyRunningDoesNothing(t *testing.T) {
	origProbe, origRun := probeDial, remoteRun
	t.Cleanup(func() { probeDial, remoteRun = origProbe, origRun })

	probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
		l, r := net.Pipe()
		t.Cleanup(func() { _ = r.Close() })
		return l, nil
	}
	runCalled := false
	remoteRun = func(*gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		runCalled = true
		return nil, nil, nil
	}

	if err := Ensure(context.Background(), &gossh.Client{}, 56788, "v1.2.2"); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if runCalled {
		t.Fatal("no remote commands should run when the server is already reachable")
	}
}

func TestEnsureInstallsOnIPv4LinuxAmd64(t *testing.T) {
	origProbe, origRun, origTag := probeDial, remoteRun, latestTag
	t.Cleanup(func() { probeDial, remoteRun, latestTag = origProbe, origRun, origTag })

	calls := 0
	probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("connection refused") // not running yet
		}
		l, r := net.Pipe()
		t.Cleanup(func() { _ = r.Close() })
		return l, nil
	}
	var commands []string
	remoteRun = func(_ *gossh.Client, cmd string, _ map[string]string) ([]byte, []byte, error) {
		commands = append(commands, cmd)
		switch {
		case strings.Contains(cmd, "uname"):
			return []byte("Linux\nx86_64\n"), nil, nil
		case strings.Contains(cmd, "curl"):
			return nil, nil, nil
		default:
			return nil, nil, errors.New("unexpected command: " + cmd)
		}
	}
	latestTag = func(context.Context) (string, error) {
		t.Fatal("latestTag must not be called when the client version is pinned")
		return "", nil
	}

	if err := Ensure(context.Background(), &gossh.Client{}, 56788, "v1.2.2"); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(commands) != 2 {
		t.Fatalf("expected uname + install script, got %v", commands)
	}
	script := commands[1]
	for _, want := range []string{
		"sship_v1.2.2_linux_amd64.zip",
		"releases/download/v1.2.2/",
		"sha256sum -c checksums.txt",
		"$HOME/.local/bin/sship",
		"--listen-addr 127.0.0.1:56788",
		"nohup",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("install script missing %q", want)
		}
	}
}

func TestEnsureResolvesLatestTag(t *testing.T) {
	origProbe, origRun, origTag := probeDial, remoteRun, latestTag
	t.Cleanup(func() { probeDial, remoteRun, latestTag = origProbe, origRun, origTag })

	probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
		l, r := net.Pipe()
		t.Cleanup(func() { _ = r.Close() })
		return l, nil // always reachable → no install needed
	}
	called := false
	latestTag = func(context.Context) (string, error) {
		called = true
		return "v9.9.9", nil
	}
	// reachable server short-circuits before version resolution, so force the
	// install path by making the first probe fail:
	probeDialCalls := 0
	probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
		probeDialCalls++
		if probeDialCalls == 1 {
			return nil, errors.New("refused")
		}
		l, r := net.Pipe()
		t.Cleanup(func() { _ = r.Close() })
		return l, nil
	}
	remoteRun = func(_ *gossh.Client, cmd string, _ map[string]string) ([]byte, []byte, error) {
		if strings.Contains(cmd, "uname") {
			return []byte("Linux\naarch64\n"), nil, nil
		}
		return nil, nil, nil
	}

	if err := Ensure(context.Background(), &gossh.Client{}, 56788, "latest"); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !called {
		t.Fatal("latestTag was not called for a 'latest' client version")
	}
}

func TestEnsureRejectsUnsupportedArch(t *testing.T) {
	origProbe, origRun := probeDial, remoteRun
	t.Cleanup(func() { probeDial, remoteRun = origProbe, origRun })
	probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
		return nil, errors.New("refused")
	}
	remoteRun = func(*gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("Linux\nmips\n"), nil, nil
	}
	if err := Ensure(context.Background(), &gossh.Client{}, 56788, "v1.2.2"); err == nil {
		t.Fatal("expected error for unsupported architecture")
	}
}
