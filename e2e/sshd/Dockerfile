FROM alpine:3.20
RUN apk add --no-cache openssh socat
RUN echo 'root:testpassword' | chpasswd
RUN printf 'PermitRootLogin yes\nPasswordAuthentication yes\nAllowTcpForwarding yes\n' > /etc/ssh/sshd_config.d/sshvpn.conf
# generate host keys at build time so container startup is instant
RUN ssh-keygen -A
EXPOSE 22
