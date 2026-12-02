package ssh

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// HostKeyCallback builds the verification callback for the configured policy.
// By default, a key present in known_hosts must match; an unknown host is
// accepted with a warning so users can pin it explicitly with ssh-keyscan.
// InsecureSkipHostKeyCheck restores the legacy accept-anything behavior.
func HostKeyCallback(conf *SshConfig) gossh.HostKeyCallback {
	if conf.HostKeyCallback != nil {
		return conf.HostKeyCallback.Callback
	}
	if conf.InsecureSkipHostKeyCheck {
		return gossh.InsecureIgnoreHostKey()
	}
	path := conf.KnownHostsPath
	if path == "" {
		path = filepath.Join(homeDir(), ".ssh", "known_hosts")
	} else if path == "~" || strings.HasPrefix(path, "~/") {
		path = filepath.Join(homeDir(), strings.TrimPrefix(path, "~"))
	}
	knownHosts, err := knownhosts.New(path)
	if err != nil {
		if os.IsNotExist(err) {
			return acceptAndWarn
		}
		return func(string, net.Addr, gossh.PublicKey) error {
			return fmt.Errorf("load known_hosts %s: %w", path, err)
		}
	}
	return func(hostname string, remote net.Addr, key gossh.PublicKey) error {
		err := knownHosts(hostname, remote, key)
		if err == nil {
			return nil
		}
		var keyErr *knownhosts.KeyError
		if errors.As(err, &keyErr) && len(keyErr.Want) == 0 {
			return acceptAndWarn(hostname, remote, key)
		}
		return fmt.Errorf("host key mismatch for %s: %w", hostname, err)
	}
}

func acceptAndWarn(hostname string, _ net.Addr, key gossh.PublicKey) error {
	log.Warnf("SSH host key for %s not in known_hosts; accepting with fingerprint %s; run ssh-keyscan and add the result to known_hosts to pin it", hostname, gossh.FingerprintSHA256(key))
	return nil
}
