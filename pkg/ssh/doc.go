// Package ssh provides SSH client functionality for sshvpn.
//
// Features:
//   - Multi-hop jump host chains (ProxyJump alias recursion with cycle detection)
//   - GSSAPI/Kerberos authentication (keytab, password, ccache)
//   - Remote command execution
package ssh
