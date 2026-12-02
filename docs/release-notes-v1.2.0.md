# v1.2.0

## Security

- SSH host-key verification now uses `~/.ssh/known_hosts` by default, with
  `--known-hosts-path` / `known-hosts-path` for custom files. Known hosts must
  present the pinned key; unknown hosts are accepted with a SHA256 fingerprint
  warning and `ssh-keyscan` guidance.
- `--insecure-skip-host-key-check` /
  `insecure-skip-host-key-check: true` provides an explicit opt-out that
  restores the legacy accept-anything behavior.
- The Android app now pins each profile's SSH host key using trust on first
  use (TOFU). Changed keys fail clearly, and the profile editor provides a
  **Clear host key pin** action for an intentional server-key replacement.

## Reliability and performance

- Added NAT-style inactivity reaping for idle UDP flows on both client and
  server, while preserving active flows and TCP half-close/drain behavior.
- Hardened tunnel and TUN forwarding against silent short writes, per-packet
  write failures, stalled close propagation, and excessive packet-drop logs.
- Added defensive engine lifecycle guards, MTU defaults/synchronization,
  socket-protection diagnostics, context propagation, and pooled forwarding
  buffers.

## Follow-up fixes

- Completed the NAT-style UDP idle reaper and SSH host-key verification
  described above, with additional engine lifecycle guards and netstack TCP
  half-close/drain fixes.
- Made Linux route setup idempotent with `ip route replace`, and ensured
  invalid log-level warnings remain visible instead of being suppressed by the
  invalid configured level.
- Mobile engine logs now use a bounded indexed ring, retaining recent entries
  without unbounded growth or repeated buffer compaction.
- Android CI now runs only for changes to Android code, shared Go packages,
  build metadata, dependencies, or its workflow; documentation-only pushes and
  pull requests skip the Android build.
