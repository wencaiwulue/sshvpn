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
