package dns

import (
	"strings"
	"testing"
)

func TestParseResolvConf(t *testing.T) {
	content := []byte(`# generated
nameserver 10.96.0.10
nameserver 8.8.8.8
search svc.cluster.local cluster.local
options ndots:5 timeout:2
`)
	r, err := ParseResolvConf(content)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Servers) != 2 || r.Servers[0] != "10.96.0.10" || r.Servers[1] != "8.8.8.8" {
		t.Errorf("servers = %v", r.Servers)
	}
	if len(r.Search) != 2 || r.Search[0] != "svc.cluster.local" {
		t.Errorf("search = %v", r.Search)
	}
	if len(r.Options) != 2 || r.Options[0] != "ndots:5" {
		t.Errorf("options = %v", r.Options)
	}
}

func TestResolvConfEmptyAndComments(t *testing.T) {
	r, err := ParseResolvConf([]byte("\n# just a comment\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Servers) != 0 {
		t.Errorf("servers = %v", r.Servers)
	}
}

func TestResolvConfRoundTrip(t *testing.T) {
	orig := &ResolvConf{
		Servers: []string{"1.1.1.1", "9.9.9.9"},
		Search:  []string{"example.com"},
		Options: []string{"ndots:2"},
	}
	parsed, err := ParseResolvConf([]byte(orig.String()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(parsed.Servers, ",") != "1.1.1.1,9.9.9.9" ||
		strings.Join(parsed.Search, ",") != "example.com" ||
		strings.Join(parsed.Options, ",") != "ndots:2" {
		t.Errorf("round trip mismatch: %v", parsed)
	}
}

func TestParseResolvConfRejectsBadServer(t *testing.T) {
	if _, err := ParseResolvConf([]byte("nameserver not-an-ip\n")); err == nil {
		t.Error("expected error for invalid nameserver")
	}
}
