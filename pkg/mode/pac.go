// Package mode implements traffic split routing (global vs PAC).
package mode

import (
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/jackwakefield/gopac"
)

// PAC wraps a parsed proxy auto-config file.
type PAC struct {
	parser *gopac.Parser
	mu     sync.Mutex // gopac's FindProxy is not documented as goroutine-safe
}

// Load parses a PAC from a local file path or an http(s):// URL.
func Load(path string) (*PAC, error) {
	p := &PAC{parser: new(gopac.Parser)}
	var err error
	if u, uerr := url.Parse(path); uerr == nil && (u.Scheme == "http" || u.Scheme == "https") {
		err = p.parser.ParseUrl(path)
	} else {
		err = p.parser.Parse(path)
	}
	if err != nil {
		return nil, fmt.Errorf("parse PAC %s: %w", path, err)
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
