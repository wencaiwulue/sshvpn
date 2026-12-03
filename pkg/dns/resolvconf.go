package dns

import (
	"fmt"
	"net"
	"os"
	"strings"
)

const resolvConfPath = "/etc/resolv.conf"

// ResolvConf is the parsed content of a resolv.conf file.
type ResolvConf struct {
	Servers []string
	Search  []string
	Options []string
}

// ParseResolvConf parses resolv.conf content (nameserver/search/options lines).
func ParseResolvConf(content []byte) (*ResolvConf, error) {
	r := &ResolvConf{}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		switch fields[0] {
		case "nameserver":
			if len(fields) < 2 {
				return nil, fmt.Errorf("nameserver line without address: %q", line)
			}
			if net.ParseIP(fields[1]) == nil {
				return nil, fmt.Errorf("invalid nameserver %q", fields[1])
			}
			r.Servers = append(r.Servers, fields[1])
		case "search":
			r.Search = append(r.Search, fields[1:]...)
		case "options":
			r.Options = append(r.Options, fields[1:]...)
			// other directives (domain, sortlist, rotate...) ignored
		}
	}
	return r, nil
}

// String serializes back to resolv.conf format.
func (r *ResolvConf) String() string {
	var b strings.Builder
	if len(r.Search) > 0 {
		fmt.Fprintf(&b, "search %s\n", strings.Join(r.Search, " "))
	}
	for _, s := range r.Servers {
		fmt.Fprintf(&b, "nameserver %s\n", s)
	}
	if len(r.Options) > 0 {
		fmt.Fprintf(&b, "options %s\n", strings.Join(r.Options, " "))
	}
	return b.String()
}

func ReadResolvConf() ([]byte, error) { return os.ReadFile(resolvConfPath) }

// FilterLoopbackServers drops loopback nameservers (127.0.0.0/8 and ::1).
// Loopback entries in a resolv.conf are local stub resolvers (systemd-resolved's
// 127.0.0.53 and friends) that are not usable once the list is written back
// as-is; the old docker resolvconf code filtered them the same way.
func FilterLoopbackServers(servers []string) []string {
	filtered := make([]string, 0, len(servers))
	for _, s := range servers {
		if ip := net.ParseIP(s); ip != nil && ip.IsLoopback() {
			continue
		}
		filtered = append(filtered, s)
	}
	return filtered
}

// WriteResolvConf writes resolv.conf preserving options. It writes via a
// temp file in the same directory and renames it into place, so readers
// never observe a partially written file (atomic replace, 0644 mode).
func WriteResolvConf(r *ResolvConf) error {
	tmp, err := os.CreateTemp("/etc", ".resolv.conf.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(r.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), resolvConfPath)
}
