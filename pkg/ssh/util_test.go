package ssh

import (
	"testing"
)

func TestParseJumpConfig(t *testing.T) {
	cases := []struct {
		name  string
		spec  string
		want  SshConfig
		fails bool
	}{
		{
			name: "full spec",
			spec: "--ssh-addr jump.example.org:2222 --ssh-username alice --ssh-password secret --ssh-keyfile /tmp/id_rsa",
			want: SshConfig{
				Addr:     "jump.example.org:2222",
				User:     "alice",
				Password: "secret",
				Keyfile:  "/tmp/id_rsa",
			},
		},
		{
			name: "gssapi flags",
			spec: "--ssh-addr jump.example.org --gssapi-password secret --gssapi-keytab /etc/krb5.keytab --gssapi-cache /tmp/ccache",
			want: SshConfig{
				Addr:             "jump.example.org",
				GSSAPIPassword:   "secret",
				GSSAPIKeytabConf: "/etc/krb5.keytab",
				GSSAPICacheFile:  "/tmp/ccache",
			},
		},
		{
			name: "alias",
			spec: "--ssh-alias bastion",
			want: SshConfig{ConfigAlias: "bastion"},
		},
		{
			// A nested jump must be quoted so it is parsed as a single flag value.
			name: "nested jump",
			spec: `--ssh-addr a.example.org --ssh-jump "--ssh-addr b.example.org"`,
			want: SshConfig{Addr: "a.example.org", Jump: "--ssh-addr b.example.org"},
		},
		{
			name: "equals form",
			spec: "--ssh-addr=jump.example.org --ssh-username=alice",
			want: SshConfig{Addr: "jump.example.org", User: "alice"},
		},
		{
			name: "quoted value",
			spec: `--ssh-addr jump.example.org --ssh-password "my secret pass"`,
			want: SshConfig{Addr: "jump.example.org", Password: "my secret pass"},
		},
		{
			name: "empty spec",
			spec: "",
			want: SshConfig{},
		},
		{
			name:  "unknown flag",
			spec:  "--ssh-addr jump.example.org --nope x",
			fails: true,
		},
		{
			name:  "missing value",
			spec:  "--ssh-addr jump.example.org --ssh-username",
			fails: true,
		},
		{
			name:  "bare token",
			spec:  "jump.example.org",
			fails: true,
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			got, err := parseJumpConfig(c.spec)
			if c.fails {
				if err == nil {
					t.Fatalf("parseJumpConfig(%q) expected error, got %+v", c.spec, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseJumpConfig(%q): %v", c.spec, err)
			}
			if *got != c.want {
				t.Fatalf("parseJumpConfig(%q) = %+v, want %+v", c.spec, *got, c.want)
			}
		})
	}
}

func TestHomeDir(t *testing.T) {
	got := homeDir()
	if got == "" {
		t.Fatal("homeDir() returned empty string")
	}
}
