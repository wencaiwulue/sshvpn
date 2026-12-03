// Package serverinstall bootstraps the sship server on a remote host over
// an established SSH connection. Used when the client is started with
// --install-server and nothing is listening on the server's loopback port:
// it detects the remote OS/arch, downloads the matching release (same version
// as the client), verifies the shipped checksums, installs to ~/.local/bin
// and starts the server detached. No root required (loopback listener).
package serverinstall

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// seams for tests
var (
	remoteRun = ssh.RemoteRun
	probeDial = func(ctx context.Context, client *gossh.Client, addr string) (net.Conn, error) {
		return client.DialContext(ctx, "tcp", addr)
	}
	latestTag = fetchLatestTag
)

const (
	releaseRepo = "wencaiwulue/sship"
	startScript = `set -e
d=$(mktemp -d)
curl -fsSL -o "$d/sship.zip" '%s'
unzip -o -d "$d" "$d/sship.zip"
cd "$d" && (sha256sum -c checksums.txt 2>/dev/null || shasum -a 256 -c checksums.txt)
mkdir -p "$HOME/.local/bin"
cp "$d/bin/sship" "$HOME/.local/bin/sship"
chmod +x "$HOME/.local/bin/sship"
nohup "$HOME/.local/bin/sship" server --listen-addr 127.0.0.1:%d >"$HOME/.sship-server.log" 2>&1 </dev/null &
`
)

// Ensure makes sure an sship server is reachable at 127.0.0.1:port on the
// remote host. If it already answers, nothing happens. Otherwise it installs
// and starts the server using the release matching the client version
// ("latest" resolves to the newest release tag).
func Ensure(ctx context.Context, client *gossh.Client, port int, version string) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if conn, err := probeDial(ctx, client, addr); err == nil {
		_ = conn.Close()
		return nil // already running
	}

	osName, arch, err := detectPlatform(client)
	if err != nil {
		return fmt.Errorf("detect remote platform: %w", err)
	}
	tag := version
	if tag == "" || tag == "latest" {
		tag, err = latestTag(ctx)
		if err != nil {
			return fmt.Errorf("resolve latest release tag: %w", err)
		}
	}
	if !strings.HasPrefix(tag, "v") {
		return fmt.Errorf("auto-install needs a released client version (got %q); download the server manually or use a release build", tag)
	}

	asset := fmt.Sprintf("sship_%s_%s_%s.zip", tag, osName, arch)
	url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", releaseRepo, tag, asset)
	stdout, stderr, err := remoteRun(client, fmt.Sprintf(startScript, url, port), nil)
	if err != nil {
		return fmt.Errorf("install server on remote: %w: %s%s", err, stdout, stderr)
	}

	// wait for the freshly started server to accept connections
	for i := 0; i < 20; i++ {
		conn, err := probeDial(ctx, client, addr)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("server installed but %s is still not accepting connections; check ~/.sship-server.log on the remote host", addr)
}

// detectPlatform maps uname output to release asset OS/arch names.
func detectPlatform(client *gossh.Client) (string, string, error) {
	out, errout, err := remoteRun(client, "uname -s && uname -m", nil)
	if err != nil {
		return "", "", fmt.Errorf("uname failed: %w: %s", err, errout)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) < 2 {
		return "", "", fmt.Errorf("unexpected uname output: %q", out)
	}
	var osName string
	switch strings.ToLower(lines[0]) {
	case "linux":
		osName = "linux"
	case "darwin":
		osName = "darwin"
	default:
		return "", "", fmt.Errorf("unsupported remote OS %q", lines[0])
	}
	var arch string
	switch lines[1] {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	case "i386", "i486", "i586", "i686":
		arch = "386"
	default:
		return "", "", fmt.Errorf("unsupported remote architecture %q", lines[1])
	}
	return osName, arch, nil
}

// fetchLatestTag resolves the newest release tag via the GitHub API.
func fetchLatestTag(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.github.com/repos/"+releaseRepo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github api: %s", resp.Status)
	}
	var body struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return body.TagName, nil
}
