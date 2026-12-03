# v1.2.1

## New

- **Per-profile IP-version selection (Android)**: the profile editor now offers
  `dual` (default), `ipv4 only` and `ipv6 only`. If a network's IPv6 path is
  broken (dual-stack sites such as Google/Bing hang while IPv4-only sites
  work), switching the profile to **ipv4 only** routes just the IPv4 family
  through the VPN.
- **Built-in PAC rules**: `--mode pac` without `--pac` now falls back to a
  bundled, MIT-licensed bypass-locals PAC
  ([ToyoDAdoubi/doubi](https://github.com/ToyoDAdoubi/doubi) `proxy.pac`):
  loopback, RFC1918, link-local, CGNAT and ULA ranges go DIRECT, everything
  else goes through the tunnel. An explicit `--pac` file or URL always wins.
- Default log level is now **debug** on both client and server.

## Full changes

- [#21](https://github.com/wencaiwulue/sship/pull/21) — built-in PAC rules +
  debug log level by default
- [#22](https://github.com/wencaiwulue/sship/pull/22) — per-profile IP-version
  selector (dual / ipv4 only / ipv6 only)
