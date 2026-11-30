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
5. [Security](./README.md#security)
6. [Development and testing](./README.md#development-and-testing)
7. [Architecture](./README.md#architecture)
8. [Roadmap](./README.md#roadmap)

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
- Android (arm64 binary; usable in [Termux](https://termux.dev) or embedded
  into your own app — bringing up the TUN device requires root on Android,
  or the VpnService API from a host app)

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

## Security

**Host key verification is not performed.** The SSH connection currently
accepts any server host key (equivalent to `ssh -o StrictHostKeyChecking=no`).
User authentication is still fully enforced (password / key / GSSAPI), but an
on-path attacker who can intercept the connection can impersonate the SSH
server (MITM) and transparently capture or modify all VPN traffic — strictly
weaker than what the `ssh` CLI gives you. Until host-key pinning against
`known_hosts` lands (planned for v1.2), run sship only over trusted networks,
or restrict exposure at the sshd layer (SSH host certificates, allow-listing,
or a dedicated port-forwarding jump host).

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

- Android (arm64) binaries ship with every release since the transport layer
  is TUN-agnostic ([issue #15](https://github.com/wencaiwulue/sship/issues/15));
  a full VpnService-based app is a separate future project.
- Transport optimizations on top of yamux: stream pooling and stream
  priorities.
