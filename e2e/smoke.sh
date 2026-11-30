#!/bin/sh
# Full-VPN smoke test (B档): brings up TUN and routes real traffic through
# the tunnel. Needs root (TUN device + routes) and a real SSH server.
#
# Usage:
#   SSHVPN_SSH_ADDR=user@host:22 SSHVPN_SSH_PASSWORD=xxx ./e2e/smoke.sh
# or:
#   SSHVPN_SSH_ADDR=user@host:22 SSHVPN_SSH_KEYFILE=~/.ssh/id_rsa ./e2e/smoke.sh
set -e
: "${SSHVPN_SSH_ADDR:?set SSHVPN_SSH_ADDR=user@host:22}"
SSHVPN_SSH_PASSWORD="${SSHVPN_SSH_PASSWORD:-}"
SSHVPN_SSH_KEYFILE="${SSHVPN_SSH_KEYFILE:-}"

# split user@host:22 into --ssh-username and --ssh-addr (host:port)
addr="$SSHVPN_SSH_ADDR"
user=""
case "$addr" in
*@*) user="${addr%%@*}"; addr="${addr#*@}" ;;
esac

go build -o bin/sshvpn ./cmd/sshvpn
args="--ssh-addr $addr"
[ -n "$user" ] && args="$args --ssh-username $user"
[ -n "$SSHVPN_SSH_PASSWORD" ] && args="$args --ssh-password $SSHVPN_SSH_PASSWORD"
[ -n "$SSHVPN_SSH_KEYFILE" ] && args="$args --ssh-keyfile $SSHVPN_SSH_KEYFILE"

sudo ./bin/sshvpn client $args &
CLIENT_PID=$!
trap 'sudo kill "$CLIENT_PID" 2>/dev/null || true' EXIT
sleep 5
# traffic must flow and DNS must resolve via the tunnel
curl -sS -m 10 -o /dev/null -w "http_code=%{http_code}\n" https://www.baidu.com
