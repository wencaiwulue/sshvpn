# SSHIP Architecture

SSHIP is a VPN built on an SSH tunnel plus the gVisor user-space network stack.
The client terminates TCP/UDP in user space, the server is the egress; the
transport between them is a single multiplexed channel riding the SSH
connection.

## Package layout

```
sship/
├── cmd/sship/              # CLI entrypoint
│   ├── main.go
│   └── cmds/                # client/server/version commands: flag binding only
├── pkg/
│   ├── config/              # YAML config loading, precedence merge, validation
│   ├── ssh/                 # dialing, authentication, jump hosts, remote exec
│   ├── tun/                 # TUN device creation, routes, wintun (Windows)
│   ├── netstack/            # gVisor stack, TCP/UDP forwarding, yamux transport
│   ├── client/              # client orchestration: wires ssh + tun + netstack
│   ├── server/              # server orchestration: yamux accept, egress dial
│   ├── dns/                 # per-platform DNS handling + resolv.conf parser
│   └── mode/                # split routing (global / pac)
├── internal/lifecycle/      # supervised actors, child cleanup, completion
├── deploy/                  # systemd unit templates
├── examples/                # client.yaml, server.yaml, proxy.pac
└── e2e/                     # docker-compose (sshd + httpbin) + e2e tests
```

## Data flow

### Global mode (base path)

The client opens one data channel to the sship server process via sshd:

```
After the SSH connection is established, the client does
ssh.Client.Dial("tcp", "127.0.0.1:56788")
  — a single direct-tcpip channel, landing on the server's loopback listener
    ├─ the client runs yamux.Client on top of that connection
    └─ the server runs yamux.Server after accepting it
  (a stock sshd does not support custom channel types, hence going through
    direct-tcpip to the loopback listener;
    deployment still needs only one sshd account; the server listens on
    127.0.0.1 only, so the security boundary = sshd authentication)

Every new TCP flow:
  gVisor netstack (on the client, terminating TCP/UDP) gets the new connection
  → opens a yamux stream (frame sent, zero network round trips)
  → first byte is the protocol identifier (0x01=TCP / 0x02=UDP)
    + proxy info (target host:port)
  → bidirectional pipe
  → the server accepts the stream → dispatches on the protocol byte
    → ReadProxyInfo → dials the target directly

UDP:
  its own yamux stream (protocol byte 0x02), datagrams carry a 2-byte length
  prefix (explicit framing)
  this fixes the old bug: UDP data on a TCP stream without framing could merge
  adjacent packets
```

A yamux stream implements `net.Conn`; the server's "parse proxy info +
bidirectional pipe" logic is unchanged — only the accept source moved from two
`net.Listener`s to one `yamux.Session`.

### PAC mode

The client's gVisor stack knows the destination address as soon as a new
connection is established (that is the proxy info sent to the server), which is
the natural decision point for split routing — the tunnel protocol does not
change at all:

```
new connection → take the target host:port
  ├─ PAC(host) == DIRECT → the client dials the target locally,
  │                        pipes locally (no SSH involved)
  └─ PAC(host) == PROXY  → the yamux tunnel path (same as global mode)
```

UDP follows the same host rule; DIRECT UDP is sent directly from the client.

PAC decision inputs are the destination **IP** addresses (DNS is resolved via
the tunnel), so PAC rules should be written against IPs — domain-based rules
only match when the client resolves the name locally. See
[examples/proxy.pac](/examples/proxy.pac).

If the PAC cannot be parsed at startup the client exits with an error (no
silent fallback to global mode); a single failed `Decide` at runtime sends that
connection through the tunnel and logs a warning.

### Supervised lifecycle cleanup

Prepare/Start workers are supervised by one Engine actor. Close stops new
flows, cancels dials, closes stack and transport, joins flows, restores the
NetworkGuard, closes TUN, then joins TUN/stack workers. Done and Connect return
only after that sequence finishes. Normal TCP half-close is unchanged.
