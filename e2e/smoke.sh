#!/bin/sh
# Full-VPN smoke test (B档): brings up TUN and routes real traffic through
# the tunnel. Needs root (TUN device + routes) and a real SSH server.
#
# Usage:
#   SSHVPN_SSH_ADDR=user@host:22 SSHVPN_SSH_PASSWORD=xxx ./e2e/smoke.sh
# or:
#   SSHVPN_SSH_ADDR=user@host:22 SSHVPN_SSH_KEYFILE=~/.ssh/id_rsa ./e2e/smoke.sh
set -e
# pipefail is not POSIX, but bash/zsh/ksh support it; enable when we can.
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi
: "${SSHVPN_SSH_ADDR:?set SSHVPN_SSH_ADDR=user@host:22}"
SSHVPN_SSH_PASSWORD="${SSHVPN_SSH_PASSWORD:-}"
SSHVPN_SSH_KEYFILE="${SSHVPN_SSH_KEYFILE:-}"
# Egress-IP endpoint used to prove the tunnel is the actual egress route.
# Overridable if the default is unreachable from the test box.
EGRESS_URL="${SSHVPN_EGRESS_URL:-https://api.ipify.org}"

# split user@host:22 into --ssh-username and --ssh-addr (host:port)
addr="$SSHVPN_SSH_ADDR"
user=""
case "$addr" in
*@*) user="${addr%%@*}"; addr="${addr#*@}" ;;
esac

# Egress IP as seen before the tunnel exists. A failure here must abort:
# without a "before" baseline we cannot prove anything about the tunnel.
before=$(curl -sS -m 15 "$EGRESS_URL") || {
    echo "ERROR: cannot fetch egress IP from $EGRESS_URL (no internet on the test box?); refusing to run a test that would verify nothing" >&2
    exit 1
}
echo "egress IP before tunnel: $before"

go build -o bin/sshvpn ./cmd/sshvpn
args="--ssh-addr $addr"
[ -n "$user" ] && args="$args --ssh-username $user"
[ -n "$SSHVPN_SSH_PASSWORD" ] && args="$args --ssh-password $SSHVPN_SSH_PASSWORD"
[ -n "$SSHVPN_SSH_KEYFILE" ] && args="$args --ssh-keyfile $SSHVPN_SSH_KEYFILE"

sudo ./bin/sshvpn client $args &
CLIENT_PID=$!
trap 'sudo kill "$CLIENT_PID" 2>/dev/null || true' EXIT
sleep 5
# The client runs as a background job, so set -e does not catch its death.
# Check liveness explicitly: a dead client means curl below would succeed
# over the host's normal route and the test would pass having verified
# nothing. Try both plain kill (works when $! is our own sudo wrapper) and
# sudo kill (in case the pid we hold is a root-owned process).
if ! kill -0 "$CLIENT_PID" 2>/dev/null && ! sudo kill -0 "$CLIENT_PID" 2>/dev/null; then
    echo "ERROR: sshvpn client exited early (bad credentials, SSH unreachable, or TUN open failure?)" >&2
    exit 1
fi
# traffic must flow and DNS must resolve via the tunnel
curl -sS -f -m 10 -o /dev/null -w "http_code=%{http_code}\n" https://www.baidu.com
# Assert the tunnel is actually the egress: the egress IP must change.
after=$(curl -sS -m 15 "$EGRESS_URL") || {
    echo "ERROR: cannot fetch egress IP from $EGRESS_URL through the tunnel" >&2
    exit 1
}
if [ "$before" = "$after" ]; then
    echo "ERROR: egress IP is unchanged ($after); traffic is NOT going through the tunnel" >&2
    exit 1
fi
echo "egress IP after tunnel: $after (tunnel is the egress)"
