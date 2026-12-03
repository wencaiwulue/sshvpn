# SSHIP

[![GitHub Workflow][1]](https://github.com/wencaiwulue/sship/actions)
[![Go Version][2]](https://github.com/wencaiwulue/sship/blob/master/go.mod)
[![Go Report][3]](https://goreportcard.com/report/github.com/wencaiwulue/sship)
[![GitHub License][4]](https://github.com/wencaiwulue/sship/blob/main/LICENSE)
[![Releases][5]](https://github.com/wencaiwulue/sship/releases)

[1]: https://img.shields.io/github/actions/workflow/status/wencaiwulue/sship/release.yml?logo=github

[2]: https://img.shields.io/github/go-mod/go-version/wencaiwulue/sship?logo=go

[3]: https://goreportcard.com/badge/github.com/wencaiwulue/sship?style=flat

[4]: https://img.shields.io/github/license/wencaiwulue/sship

[5]: https://img.shields.io/github/v/release/wencaiwulue/sship?logo=smartthings

[中文](README_ZH.md) | [English](README.md)

A safety virtual personal network over SSH and Gvisor

## Content

1. [QuickStart](./README.md#quickstart)
2. [Configuration](./README.md#configuration)
3. [Functions](./README.md#functions)
4. [Run as a systemd service](./README.md#run-as-a-systemd-service)
5. [Android](./README.md#android)
6. [Security](./README.md#security)
7. [Development and testing](./README.md#development-and-testing)
8. [Architecture](./README.md#architecture)
9. [Roadmap](./README.md#roadmap)

## QuickStart

### Install server(On ssh server)

SSH login to your ssh server

#### Download sship binary

Grab the latest release from
[releases](https://github.com/wencaiwulue/sship/releases/latest) and download
the archive for the server platform, for example for linux/amd64:

```shell
VERSION=<latest release tag>
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${VERSION}/sship_${VERSION}_linux_amd64.zip && unzip -d sship sship.zip && mv ./sship/bin/sship /usr/local/bin
```

#### Run server

```shell
nohup sship server &
```

Or with a config file (recommended, see [Configuration](./README.md#configuration)):

```shell
nohup sship server --config /etc/sship/server.yaml &
```

The server only listens on the loopback interface (`127.0.0.1:56788` by
default) and is reached through sshd's `direct-tcpip` forwarding, so the
security boundary is your SSH authentication — no extra port is exposed.

**Auto-install the server (CLI default).** When nothing is listening on the
remote loopback port, the CLI silently installs and starts the server over
SSH: it detects the remote OS/arch, downloads the release matching the client
version, verifies the shipped checksums, installs to `~/.local/bin` (no root
needed) and starts the server detached. Opt out with
`--install-server=false` (YAML: `install-server: false`). The Android app
keeps this behind a per-profile **"Auto-install server if absent"** toggle
(off by default).

### Install client(On local computer)

Download from GitHub release
[release](https://github.com/wencaiwulue/sship/releases/latest)

```shell
➜  sship version
SSHIP: CLI
    Version: v1.1.0
    Branch: HEAD
    Git commit: 459082458113b828a5d73c718be42631699b44b2
    Built time: 2026-11-30 15:25:26
    Built OS/Arch: linux/amd64
    Built Go version: go1.26
```

## Configuration

Both the client and the server accept a YAML config file via `--config`.
Precedence: built-in defaults < YAML file < explicit command-line flags (flags
you did not pass explicitly do not override the file).

`examples/client.yaml`:

```yaml
ssh:
  addr: 203.0.113.10:22
  username: root
  keyfile: ~/.ssh/id_rsa    # password / gssapi-* 亦可

mode: global                # global | pac
pac: /etc/sship/proxy.pac  # 本地路径或 https URL，mode=pac 时必填
stack: dual                 # ipv4 | ipv6 | dual
extra-cidr:
  - 192.168.0.0/24
port: 56788                 # server 环回监听端口，与 server 约定
log-level: info
```

`examples/server.yaml`:

```yaml
listen-addr: 127.0.0.1:56788  # 只监听环回，经由 sshd 认证的转发连接可达
log-level: info
```

Notes:

- The **client** config contains SSH credentials in plain text — set its mode
  to `600`, and prefer `keyfile` or an ssh `config-alias` over passwords.
  The **server** config contains no secrets — keep it root-owned and world
  readable (`0644`); the systemd unit runs the server under a `DynamicUser`,
  which cannot read a `0600` file.
- Most config keys can equally be passed as CLI flags
  (`--ssh-addr`, `--mode`, `--pac`, `--stack`, `--extra-cidr`, `--port`, ...).
  Exceptions: `log-level` and `ssh.jump` are config-file only — there are no
  `--log-level` or `--ssh-jump` flags.

### A single port flag

`--tcp-port`/`--udp-port` are gone: TCP and UDP data now travel over the same
multiplexed channel, so there is only `--port` (default `56788`), which is the
server's loopback listen port and must match on both ends. The tunnel protocol
also changed with v1.1.0 (yamux + protocol byte + explicit UDP framing), so
**the client and the server must be the same version**; an old client works
with an old server, but not with a new one.

### CLI failure behavior

Invalid modes such as `--mode bogus` are rejected with an error; the client
does not silently fall back to global mode. If the tunnel dies, the CLI logs
`tunnel closed` before exiting with a non-zero status.

## Functions

### Connect to remote ssh server network

```shell
➜  ~ sship client --ssh-addr xxx.xxx.xxx.xxx:22 --ssh-username root --ssh-password xxx
DEBU[0000] [sudo --preserve-env sship client --ssh-addr xxx.xxx.xxx.xxx:22 --ssh-username root --ssh-password xxx]
DEBU[0001] [tun] ifconfig utun9 inet 223.253.0.1/32 223.253.0.1 mtu 1500 up
DEBU[0001] [tun] ifconfig utun9 inet6 ::1 prefixlen 128 alias
DEBU[0001] [tun] route add -net xxx.xxx.xxx.xxx/32 -interface utun9
DEBU[0001] [tun] route add -net xxx.xxx.xxx.xxx/32 -interface utun9
DEBU[0001] [tun] 223.253.0.1: name: utun9, mtu: 1500, addrs: [223.253.0.1/32 fe80::bed0:74ff:fe4c:9790/64 ::1/128]
DEBU[0001] networksetup -getdnsservers Wi-Fi
DEBU[0001] networksetup -setdnsservers Wi-Fi xxx.xxx.xxx.xxx
INFO[0001] you can use VPN now~
...
```

Leave this terminal alone

```shell
➜  ~ curl www.google.com -L
<!doctype html><html itemscope="" itemtype="http://schema.org/WebPage" lang="en-SG"><head><meta content="text/html; charset=UTF-8" http-equiv="Content-Type"><meta content="/images/branding/googleg/1x/googleg_standard_color_128dp.png" itemprop="image"><title>Google</title><script nonce="KGbHmdii_0HKvWBmaQ_OAQ">...
```

The same connection works with a config file:

```shell
➜  ~ sship client --config /etc/sship/client.yaml
```

### PAC split routing

Instead of sending everything through the VPN, a PAC file decides per
destination whether to go DIRECT (local) or PROXY (through the tunnel):

```shell
➜  ~ sship client --config /etc/sship/client.yaml --mode pac --pac /etc/sship/proxy.pac
```

`--pac` accepts a local file path or an http(s) URL. See
[examples/proxy.pac](/examples/proxy.pac) for a starter file.

**Built-in rules:** `--mode pac` without `--pac` uses a bundled PAC that
bypasses local/private networks (loopback, RFC1918, link-local, CGNAT, ULA)
and proxies everything else. The bundled rules are the MIT-licensed
[ToyoDAdoubi/doubi](https://github.com/ToyoDAdoubi/doubi) `proxy.pac`
(IP-range based, matching the caveat below). An explicit `--pac` always wins.

**Caveat — IPs, not domains:** routing decisions see the destination *IP*
(DNS is resolved via the tunnel), so write IP-based rules in your PAC
(`isInNet`, ...). Domain-based rules (`shExpMatch` on `host`) only match when
the client resolves the name locally. A PAC that fails to load or parse at
startup aborts the client (no silent fallback to global mode); a single
failed decision at runtime sends that connection through the tunnel and logs
a warning.

### Open local PC browser to visit web via SSH server network

### Multiple Protocol

- TCP
- UDP

### Cross-platform

- macOS
- Linux
- Windows
- Android (arm64 binary for [Termux](https://termux.dev); the sship Android
  app uses VpnService and does not require root)

## Run as a systemd service

Unit templates live in [deploy/](/deploy): `sship-server.service` (unprivileged,
`DynamicUser=yes`) and `sship-client.service` (needs `CAP_NET_ADMIN` for the
TUN device, hardened otherwise).

```shell
# on the server
sudo cp deploy/sship-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-server

# on the client
sudo cp deploy/sship-client.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-client
```

The templates expect the binary at `/usr/local/bin/sship` and the config at
`/etc/sship/*.yaml` (copy from [examples/](/examples)). Both units use
`Restart=on-failure`, and the client cleans up TUN/routes/DNS before exiting
non-zero, so restarts are safe.

On Linux the client rewrites `/etc/resolv.conf` to point DNS through the
tunnel — this is by design. The rewrite is atomic (temp file in `/etc` +
rename), so the client unit grants write access to the whole `/etc` directory
(`ReadWritePaths=/etc`) rather than the single file; everything else stays
read-only under `ProtectSystem=strict` + `ProtectHome`. The server config is
read by a `DynamicUser`, so keep `/etc/sship/server.yaml` root-owned and world
readable (`0644`).

## Android

The Android app supports arm64 devices running Android 8.0 (API 26) or later.
It uses Android's `VpnService` API to create the TUN interface and route traffic,
so **no root access is required**. Android displays a VPN consent dialog before
the first connection and keeps a foreground-service notification visible while
the tunnel is active.

**Per-app VPN exclusion:** the profile editor's **Excluded apps** picker lets
you choose installed apps whose traffic bypasses the VPN entirely (via
`VpnService.addDisallowedApplication`). Use it for banking/payment apps like
Alipay that detect the VPN interface and show a security warning — excluding
them makes those apps work normally without any PAC/IP rules.

**IP version per profile:** the profile editor has a stack selector — `dual`
(default), `ipv4 only`, `ipv6 only`. If a network's IPv6 path is broken
(e.g. dual-stack sites like Google/Bing hang while IPv4-only sites work),
switching the profile to **ipv4 only** routes just the IPv4 family through the
VPN and leaves the rest alone.

### Install and connect

1. Download `sship-app_<tag>.apk` from
   [Releases](https://github.com/wencaiwulue/sship/releases), allow installs
   from your browser or file manager when Android prompts, and install the APK.
   Only signed APKs are attached to releases.
2. Open **Profiles → Add profile**. Enter the SSH server address as
   `host:port`, the username, the sship server port (default `56788`), and
   either a password or **Import key file**. Imported private keys are copied
   into app-private storage.
3. Select the profile, open **Connect**, and tap **Connect**. Approve Android's
   **VPN connection request** consent dialog. The status changes to Connected
   and the persistent notification provides a **Disconnect** action.

A profile in **pac** mode accepts an imported PAC file (copied into app-private
storage) or an HTTPS URL. Use IP-based
rules: `DIRECT` connections bypass the tunnel (including local-network access),
while `PROXY` connections use the SSH server. The **Logs** tab shows engine
messages for SSH dialing, tunnel setup, forwarding, and reconnect failures.
A connect cycle makes at most **five total attempts**. Fresh connects start
immediately; after a runtime drop, retries use exponential backoff from 1 to 16
seconds. Authentication failures, denied/revoked consent, refused connections,
and permanent configuration errors (invalid SSH/mode/PAC/key settings,
unresolvable hostnames, or loopback-only remote DNS) stop immediately. Other
transient failures end in Failed after the fifth attempt for manual retry.

SSH passwords and imported keys are stored in app-private storage, not in a
hardware-backed keystore. Anyone who gains access to that data on an unlocked
or compromised device can recover the credentials; this is the same general
credential-at-rest exposure as the CLI's plaintext `0600` YAML file, not a
defense against device compromise. Android cloud backup and device-to-device
transfer are disabled for the entire app (`android:allowBackup="false"`), so
profiles, passwords, PAC files, and private keys are never copied by those
mechanisms.

For release validation on a real device, follow the
[Android smoke checklist](docs/android-smoke-checklist.md).

### Build and sign a release APK

Contributors need Go 1.26, Java 17, Gradle 8.12, and an Android SDK with NDK.
The `go.mod` tool directives pin gomobile and gobind. Put the pinned gobind on
`PATH`, then build the AAR plus debug and release APKs:

```shell
mkdir -p "$(go env GOPATH)/bin"
go build -o "$(go env GOPATH)/bin/gobind" golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"
make android
```

To produce an installable release APK locally, place your keystore at
`android/release.keystore` and create `android/keystore.properties`:

```properties
storeFile=release.keystore
storePassword=<keystore password>
keyAlias=<key alias>
keyPassword=<key password>
```

Both signing files are gitignored. With that file present, `make android`
produces the signed
`android/app/build/outputs/apk/release/app-release.apk`. Without it, the output
is `app-release-unsigned.apk`, which is a build-check artifact and **cannot be
installed**.

For CI signing, configure these four repository secrets: `ANDROID_KEYSTORE`
(base64-encoded keystore), `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`,
and `ANDROID_KEY_PASSWORD`. The Android workflow signs when the keystore secret
is present. The release-upload workflow names a signed APK
`sship-app_<tag>.apk`; if signing secrets are absent, it logs a notice and skips
the upload rather than shipping an unsigned, non-installable artifact.

## Security

### SSH host-key verification

The CLI checks the server key against `~/.ssh/known_hosts` by default. Set
`--known-hosts-path` (YAML: `known-hosts-path`) to use another file. If the
host is already listed, a changed key is a fatal error and the connection is
refused. If the host is not listed, v1.2 accepts it for compatibility but logs
a warning containing its SHA256 fingerprint. To pin an unknown host, verify
that fingerprint through a trusted channel, then add the host with
`ssh-keyscan` (for example, `ssh-keyscan -p 22 example.com >> ~/.ssh/known_hosts`).

`--insecure-skip-host-key-check` (YAML:
`insecure-skip-host-key-check: true`) restores the legacy accept-anything
behavior. This disables protection against server impersonation and should only
be used when you understand the risk.

The Android app uses per-profile trust on first use (TOFU): after the first
successful connection it stores the server's SHA256 fingerprint in the profile,
and later connections must present the same key. A changed key fails with a
"host key changed" error. If the server key was replaced intentionally, open
**Profiles → Edit**, tap **Clear host key pin**, save, and reconnect to trust
the new key. As with any TOFU system, make the first connection on a trusted
network or verify the displayed fingerprint independently.

### IPv6 capability probe (privacy note)

On every connect the engine probes the server's IPv6 capability by opening a
short TCP connection from the server to two public DNS providers
(`[2001:4860:4860::8888]:443` Google, `[2606:4700:4700::1111]:443`
Cloudflare) through the SSH connection. This is the standard connectivity
check and is what makes dual-stack sessions fall back to IPv4-only when the
server has no IPv6. It means the server's IP is visible to those two public
services on each connect; no user traffic is sent to them.

## Development and testing

```shell
go test ./...    # unit tests
make test-e2e    # tier-A e2e: docker-compose (sshd + httpbin), no root needed
```

Tier-B smoke test (`make smoke-test`) runs the real client with a TUN device
and routes real traffic through the tunnel. It needs `sudo` and a real SSH
server:

```shell
SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_PASSWORD=xxx make smoke-test
# or: SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_KEYFILE=~/.ssh/id_rsa make smoke-test
```

Caveat: the test asserts that the public egress IP changes once the tunnel is
up. That assertion can false-negative when the test machine and the SSH server
share the same public egress IP (e.g. both behind the same NAT/office exit) —
the tunnel works, but the IP does not change.

`make smoke-linux` is the automated Linux variant: it runs the same kind of
real-client test inside a privileged docker container that gets a real kernel
TUN device (`/dev/net/tun`), so the Linux TUN/route/resolv.conf code paths are
exercised in CI without a physical Linux host. `make smoke-test` above remains
the way to validate against a real external SSH server.

## Architecture

Architecture can be found [here](/docs/en/Architecture.md).

## Roadmap

- Android arm64 binaries and the no-root VpnService-based app ship with
  releases ([issue #15](https://github.com/wencaiwulue/sship/issues/15)); see
  [Android](#android) above.
- Transport optimizations on top of yamux: stream pooling and stream
  priorities.
