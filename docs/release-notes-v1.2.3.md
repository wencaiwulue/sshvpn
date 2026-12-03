# v1.2.3

## New

- **Auto-install the server over SSH** (CLI default, opt-out with
  `--install-server=false` or YAML `install-server: false`): when the remote
  loopback port has no listener, the client detects the remote OS/arch,
  downloads the release matching its own version, verifies the shipped
  checksums, installs to `~/.local/bin` (no root) and starts the server
  detached. The Android app has a per-profile **Auto-install server if absent**
  toggle (off by default).
- **Per-app VPN exclusion** (Android): the profile editor's **Excluded apps**
  picker excludes selected packages via `VpnService.addDisallowedApplication`,
  so banking/payment apps like Alipay stop warning about the VPN interface and
  work normally.
- **Log-level filter on the logs page** (Android): debug/info/warn/error chips
  filter display, copy and share.
- **State-dependent connect icon** (Android): play triangle when disconnected,
  stop square when connected.
- **Mode captions and a compact IP-version dropdown** (Android): global/pac
  gets an explanatory caption; dual/ipv4/ipv6 is a single-line dropdown instead
  of three overflowing chips.

## Full changes

- [#30](https://github.com/wencaiwulue/sship/pull/30) — --install-server
- [#31](https://github.com/wencaiwulue/sship/pull/31) — log filter + connect icon
- [#32](https://github.com/wencaiwulue/sship/pull/32) — per-app VPN exclusion
- [#33](https://github.com/wencaiwulue/sship/pull/33) — mode captions + IP-version dropdown
