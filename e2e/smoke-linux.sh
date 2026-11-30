#!/bin/sh
# Tier-B Linux TUN smoke: run the REAL sshvpn client (not a test double) with
# a kernel TUN device inside a privileged container, and route real traffic
# through the tunnel. Closes the "linux TUN path never executed" gap on
# every push via CI (and locally via `make smoke-linux`).
#
# Stack (e2e/smoke-compose.yml, project "sshvpn-smoke"):
#   client [tunnelnet] --SSH--> sshd [tunnelnet + targetnet] --> httpbin [targetnet]
# httpbin is NOT on the client's network and docker isolates the two bridges,
# so the only route from client to httpbin is through the tunnel:
#   utun -> gVisor stack -> forwarder -> yamux over direct-tcpip -> server
#   -> dial 172.28.2.100:80.
#
# Asserts, in order:
#   1. baseline: httpbin is unreachable before the client starts
#   2. tunnel:  HTTP 200 from httpbin with the client up
#   3. SIGTERM: `systemctl stop`-style shutdown exits the client cleanly and
#      the TUN route (172.28.2.0/24) is gone afterwards
#   4. post:    httpbin is unreachable again after the client stopped
set -e
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi
cd "$(dirname "$0")/.."

TARGET_IP=172.28.2.100
TARGET_CIDR=172.28.2.0/24

# The client binary runs inside the container, so build it for the docker
# engine's architecture (amd64 in CI, arm64 on Apple Silicon).
GOARCH=$(docker version --format '{{.Server.Arch}}')
[ -n "$GOARCH" ] || { echo "error: docker daemon not reachable" >&2; exit 1; }
CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" go build -o bin/sshvpn ./cmd/sshvpn

compose="docker compose -f e2e/smoke-compose.yml"
cleanup() { $compose down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

$compose up -d --build

# wait for sshd + the sshvpn server inside it
for i in $(seq 1 30); do
  if $compose exec -T sshd sh -c 'nc -z 127.0.0.1 22 && nc -z 127.0.0.1 56788' 2>/dev/null; then
    break
  fi
  [ "$i" = 30 ] && { echo "ERROR: sshd/sshvpn server did not come up" >&2; exit 1; }
  sleep 1
done

# docker bind-mounts /etc/resolv.conf into the container; the client's atomic
# rewrite (temp file + rename) cannot rename over a mount point, so replace
# the mount with a plain file first.
$compose exec -T client sh -c '
  umount /etc/resolv.conf 2>/dev/null || true
  printf "nameserver 127.0.0.11\n" > /etc/resolv.conf'

# 1. baseline: no tunnel, no path (docker isolates tunnelnet from targetnet)
if $compose exec -T client curl -s -m 3 -o /dev/null "http://$TARGET_IP/get"; then
  echo "ERROR: httpbin reachable without the tunnel; the isolation premise of this smoke is broken" >&2
  exit 1
fi
echo "baseline: httpbin unreachable without tunnel (as expected)"

# 2. start the real client; log + pid in the container for later checks
$compose exec -T -d client sh -c '
  echo $$ > /tmp/sshvpn.pid
  exec sshvpn client --ssh-addr sshd:22 --ssh-username root --ssh-password testpassword \
    --port 56788 --extra-cidr '"$TARGET_CIDR"' > /tmp/sshvpn.log 2>&1'

for i in $(seq 1 30); do
  if $compose exec -T client grep -q "sshvpn is up" /tmp/sshvpn.log 2>/dev/null; then
    break
  fi
  if ! $compose exec -T client sh -c 'kill -0 $(cat /tmp/sshvpn.pid)' 2>/dev/null; then
    echo "ERROR: sshvpn client exited early:" >&2
    $compose exec -T client cat /tmp/sshvpn.log >&2 || true
    exit 1
  fi
  [ "$i" = 30 ] && { echo "ERROR: client did not come up:" >&2; $compose exec -T client cat /tmp/sshvpn.log >&2 || true; exit 1; }
  sleep 1
done
echo "client: TUN up (see /tmp/sshvpn.log in the client container)"

if $compose exec -T client curl -s -m 10 -o /dev/null -f -w "tunnel: http_code=%{http_code}\n" "http://$TARGET_IP/get"; then
  echo "tunnel: HTTP request went through the TUN path"
else
  echo "ERROR: HTTP request through the tunnel failed" >&2
  $compose exec -T client cat /tmp/sshvpn.log >&2 || true
  exit 1
fi

# 3. SIGTERM = systemd's stop signal (F1): must exit cleanly and remove routes
CLIENT_PID=$($compose exec -T client cat /tmp/sshvpn.pid)
$compose exec -T client kill -TERM "$CLIENT_PID"
for i in $(seq 1 15); do
  if ! $compose exec -T client kill -0 "$CLIENT_PID" 2>/dev/null; then
    break
  fi
  [ "$i" = 15 ] && { echo "ERROR: client did not exit within 15s of SIGTERM" >&2; exit 1; }
  sleep 1
done
echo "shutdown: client exited after SIGTERM"

if [ -n "$($compose exec -T client ip route show "$TARGET_CIDR")" ]; then
  echo "ERROR: route $TARGET_CIDR still present after shutdown" >&2
  $compose exec -T client ip route >&2 || true
  exit 1
fi
echo "shutdown: TUN route removed"

# 4. post: with the client gone the target is unreachable again
if $compose exec -T client curl -s -m 3 -o /dev/null "http://$TARGET_IP/get"; then
  echo "ERROR: httpbin reachable with the client stopped; the earlier 200 may not have gone through the tunnel" >&2
  exit 1
fi
echo "post: httpbin unreachable again (200 above really went through the tunnel)"

echo "SMOKE LINUX OK"
