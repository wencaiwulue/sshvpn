package ssh

import "errors"

var (
	// ErrSSHConnect indicates an SSH dial/handshake/jump-host reachability failure.
	ErrSSHConnect = errors.New("ssh connection failed")
	// ErrSSHAuth indicates an SSH authentication failure (password/key rejected, key read/parse).
	ErrSSHAuth = errors.New("ssh authentication failed")
	// ErrSSHConfig indicates an invalid SSH jump spec / config (jump flags, circular ProxyJump).
	ErrSSHConfig = errors.New("ssh config invalid")
	// ErrGSSAPI indicates a GSSAPI/Kerberos failure (krb5.conf/keytab/ccache/login/token).
	ErrGSSAPI = errors.New("gssapi authentication failed")
)
