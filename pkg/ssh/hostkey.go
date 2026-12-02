package ssh

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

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
	} else {
		path = expandHomePath(path)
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

// hostKeyIdentity preserves the SSH config alias as the known_hosts lookup
// name while the connection itself continues to dial the resolved address.
// NewClientConn passes this value to HostKeyCallback; knownhosts.Normalize
// removes the default port and brackets non-default alias ports as expected.
func hostKeyIdentity(conf *SshConfig) string {
	if conf.ConfigAlias == "" {
		return conf.Addr
	}
	_, port, err := net.SplitHostPort(conf.Addr)
	if err != nil {
		port = "22"
	}
	return net.JoinHostPort(conf.ConfigAlias, port)
}

func acceptAndWarn(hostname string, _ net.Addr, key gossh.PublicKey) error {
	log.Warnf("SSH host key for %s not in known_hosts; accepting with fingerprint %s; run ssh-keyscan and add the result to known_hosts to pin it", hostname, gossh.FingerprintSHA256(key))
	return nil
}
