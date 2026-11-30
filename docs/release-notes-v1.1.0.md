# v1.1.0

## New
- PAC split-routing mode: `--mode pac --pac <file|url>`
- YAML configuration for client and server (`--config`)
- yamux multiplexing: one SSH channel for all flows (faster connection setup)
- Explicit UDP framing (fixes UDP packet merge/split bug)
- systemd unit templates in deploy/

## Breaking
- `--tcp-port`/`--udp-port` replaced by `--port` (default 56788)
- Client and server must be the same version
- YAML key renames (pre-release rename, only affects configs written against
  early v1.1.0 drafts): `gssapi-keytab-conf` → `gssapi-keytab`,
  `gssapi-cache-file` → `gssapi-cache` (the YAML keys now match the CLI flag
  names)

## Internal
- No more kubevpn/docker/k8s dependencies; all needed code extracted in-tree
- Module path fixed: github.com/wencaiwulue/sshvpn
- Unit + end-to-end test coverage, CI with lint and e2e

## Known limitations
- The SSH client does not verify the server host key (inherited from v1.0.0);
  user authentication is enforced, but the connection is exposed to MITM by an
  on-path attacker. Use trusted networks or sshd-layer measures (host
  certificates / allow-lists) until host-key pinning against `known_hosts`
  lands in v1.2 (see the Security section of the README).
