package ssh

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kballard/go-shellquote"
)

// homeDir returns the current user's home directory, replacing the
// k8s.io/client-go/util/homedir helper used by the original code.
func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	for _, env := range []string{"HOME", "USERPROFILE"} {
		if h := os.Getenv(env); h != "" {
			return h
		}
	}
	return ""
}

// expandHomePath expands a leading tilde using either slash convention. YAML
// configuration is portable, so a native Windows "~\\..." path is recognized
// even when the expansion itself is unit-tested on another platform.
func expandHomePath(path string) string {
	if path == "" || path[0] != '~' {
		return path
	}
	remainder := strings.ReplaceAll(path[1:], `\`, "/")
	return filepath.Join(homeDir(), filepath.FromSlash(remainder))
}

// parseJumpConfig parses a jump-host spec such as
// "--ssh-addr jump.example.org --ssh-username alice --gssapi-password xxx"
// into an SshConfig. It replaces the pflag/AddSshFlags based parsing used by
// the original code. Flags may be given as "--flag value" or "--flag=value".
func parseJumpConfig(spec string) (*SshConfig, error) {
	args, err := shellquote.Split(spec)
	if err != nil {
		return nil, err
	}
	conf := &SshConfig{}
	for i := 0; i < len(args); i++ {
		name := args[i]
		if !strings.HasPrefix(name, "--") {
			return nil, fmt.Errorf("unexpected token %q in SSH jump spec", name)
		}
		var value string
		if key, v, ok := strings.Cut(name, "="); ok {
			name = key
			value = v
		} else {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("missing value for flag %q", name)
			}
			i++
			value = args[i]
		}
		switch strings.TrimPrefix(name, "--") {
		case "ssh-addr":
			conf.Addr = value
		case "ssh-username":
			conf.User = value
		case "ssh-password":
			conf.Password = value
		case "ssh-keyfile":
			conf.Keyfile = value
		case "ssh-alias":
			conf.ConfigAlias = value
		case "ssh-jump":
			conf.Jump = value
		case "gssapi-password":
			conf.GSSAPIPassword = value
		case "gssapi-keytab":
			conf.GSSAPIKeytabConf = value
		case "gssapi-cache":
			conf.GSSAPICacheFile = value
		default:
			return nil, fmt.Errorf("unknown SSH jump flag %q", name)
		}
	}
	return conf, nil
}
