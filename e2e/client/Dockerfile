FROM alpine:3.20
# iproute2: the linux client shells out to `ip` for TUN setup (pkg/tun
# tun_linux.go); curl: the driver script's tunnel assertions.
RUN apk add --no-cache iproute2 curl
# Stay alive so the driver script can start/stop the sshvpn client with
# docker compose exec.
CMD ["tail", "-f", "/dev/null"]
