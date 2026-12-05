// Package mode implements traffic split routing (global vs PAC).
package mode

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackwakefield/gopac"
)

// builtinPAC is a complete, MIT-licensed PAC that bypasses local/private
// networks and proxies everything else. Source: ToyoDAdoubi/doubi's
// other/proxy.pac (https://github.com/ToyoDAdoubi/doubi). Any non-DIRECT
// entry means "through the tunnel" (see Decide).
//
//go:embed builtin.pac
var builtinPAC string

// PAC wraps a parsed proxy auto-config file.
type PAC struct {
	parser *gopac.Parser
	mu     sync.Mutex // gopac's FindProxy is not documented as goroutine-safe
}

const pacHTTPTimeout = 30 * time.Second

var pacHTTPClient = &http.Client{Timeout: pacHTTPTimeout}

// Load parses a PAC from a local file path or an http(s):// URL.
// An empty path loads the built-in rules (bypass local/private networks).
func Load(ctx context.Context, path string) (*PAC, error) {
	if path == "" {
		return loadString(builtinPAC)
	}
	p := &PAC{parser: new(gopac.Parser)}
	if u, err := url.Parse(path); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("parse PAC %s: %w", path, err)
		}
		resp, err := pacHTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("parse PAC %s: %w", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("parse PAC %s: HTTP %s", path, resp.Status)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("parse PAC %s: %w", path, err)
		}
		if err := p.parser.ParseBytes(body); err != nil {
			return nil, fmt.Errorf("parse PAC %s: %w", path, err)
		}
		return p, nil
	}
	if err := p.parser.Parse(path); err != nil {
		return nil, fmt.Errorf("parse PAC %s: %w", path, err)
	}
	return p, nil
}

// loadString parses PAC content without a file on disk (used for the
// built-in rules, which are embedded in the binary).
func loadString(content string) (*PAC, error) {
	p := &PAC{parser: new(gopac.Parser)}
	if err := p.parser.ParseBytes([]byte(content)); err != nil {
		return nil, fmt.Errorf("parse built-in PAC: %w", err)
	}
	return p, nil
}

// Decide evaluates the PAC for host. Returns direct=true when the first PAC
// entry is DIRECT; direct=false for PROXY/SOCKS/HTTPS entries. On evaluation
// error the caller should tunnel and warn (see spec).
func (p *PAC) Decide(host string) (direct bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, err := p.parser.FindProxy(fmt.Sprintf("https://%s/", host), host)
	if err != nil {
		return false, fmt.Errorf("FindProxy(%s): %w", host, err)
	}
	first := strings.Split(entry, ";")[0]
	fields := strings.Fields(strings.TrimSpace(first))
	if len(fields) == 0 {
		return false, nil
	}
	return strings.EqualFold(fields[0], "DIRECT"), nil
}
