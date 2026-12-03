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

## 内容

1. [快速开始](./README_ZH.md#快速开始)
2. [配置文件](./README_ZH.md#配置文件)
3. [功能](./README_ZH.md#功能)
4. [以 systemd 服务运行](./README_ZH.md#以-systemd-服务运行)
5. [Android](./README_ZH.md#android)
6. [安全性](./README_ZH.md#安全性)
7. [开发与测试](./README_ZH.md#开发与测试)
8. [架构](./README_ZH.md#架构)
9. [Roadmap](./README_ZH.md#roadmap)

## 快速开始

### 安装 server（在 ssh server 上）

SSH 登录到 ssh server 上

#### 下载 sship 二进制

从最新
[发布页](https://github.com/wencaiwulue/sship/releases/latest)
下载对应平台的压缩包，例如 linux/amd64：

```shell
VERSION=<最新 release tag>
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${VERSION}/sship_${VERSION}_linux_amd64.zip && unzip -d sship sship.zip && mv ./sship/bin/sship /usr/local/bin
```

#### 运行 server

```shell
nohup sship server &
```

或者使用配置文件（推荐，见[配置文件](./README_ZH.md#配置文件)）：

```shell
nohup sship server --config /etc/sship/server.yaml &
```

server 只监听环回地址（默认 `127.0.0.1:56788`），经由 sshd 的
`direct-tcpip` 转发访问，因此安全边界就是 SSH 认证 —— 不会额外暴露端口。

**自动安装服务端（CLI 默认开启）。** 当远端环回端口没有服务监听时，CLI 会
静默地通过 SSH 安装并启动服务端：探测远端 OS/架构、下载与客户端同版本的
release、校验随包 checksum、安装到 `~/.local/bin`（无需 root）并后台启动。
可用 `--install-server=false`（YAML：`install-server: false`）关闭。
Android App 则通过每个配置的 **"Auto-install server if absent"** 开关控制
（默认关闭）。

### 安装 client（在本地电脑上）

从 Github 下载
[下载](https://github.com/wencaiwulue/sship/releases/latest)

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

## 配置文件

client 与 server 都支持通过 `--config` 传入 YAML 配置文件。
优先级：内置默认值 < YAML 文件 < 显式命令行参数（未显式传入的 flag
不会覆盖文件值）。

`examples/client.yaml`：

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

`examples/server.yaml`：

```yaml
listen-addr: 127.0.0.1:56788  # 只监听环回，经由 sshd 认证的转发连接可达
log-level: info
```

注意：

- **客户端**配置文件中凭据为明文 —— 请将其权限设为 `600`，并优先使用
  `keyfile` 或 ssh 的 `config-alias` 而非密码。**服务端**配置不含任何机密 ——
  保持 root 所有、其他用户可读（`0644`）即可；systemd unit 以 `DynamicUser`
  运行 server，读不了 `0600` 的文件。
- 绝大多数配置键同样可以以命令行参数传入
  （`--ssh-addr`、`--mode`、`--pac`、`--stack`、`--extra-cidr`、`--port` 等）。
  例外：`log-level` 与 `ssh.jump` 仅支持配置文件 —— 没有
  `--log-level` / `--ssh-jump` 这样的 flag。

### 单一端口参数

`--tcp-port`/`--udp-port` 已移除：TCP 与 UDP 数据合并走同一条多路复用通道，
只需 `--port`（默认 `56788`），即 server 的环回监听端口，两端必须一致。
v1.1.0 起隧道协议也发生变化（yamux + 协议字节 + 显式 UDP 分帧），因此
**客户端与服务端必须同版本**；旧版客户端配旧版服务端仍可用，但不能与新版混用。

### CLI 故障行为

`--mode bogus` 等无效 mode 会报错，客户端不会静默回退到 global 模式。隧道意外断开时，CLI 会先记录 `tunnel closed` 日志，再以非零状态码退出。

## 功能

### 连接到远程 SSH server 的网络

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

不要关闭这个终端，保持它一直运行，新开一个终端，尝试 ```curl www.google.com -L```

```shell
➜  ~ curl www.google.com -L
<!doctype html><html itemscope="" itemtype="http://schema.org/WebPage" lang="en-SG"><head><meta content="text/html; charset=UTF-8" http-equiv="Content-Type"><meta content="/images/branding/googleg/1x/googleg_standard_color_128dp.png" itemprop="image"><title>Google</title><script nonce="KGbHmdii_0HKvWBmaQ_OAQ">...
```

同样可以使用配置文件：

```shell
➜  ~ sship client --config /etc/sship/client.yaml
```

### PAC 分流

不把所有流量都送进 VPN，而是由 PAC 文件按目标逐条决定：DIRECT
（本机直连）还是 PROXY（走隧道）：

```shell
➜  ~ sship client --config /etc/sship/client.yaml --mode pac --pac /etc/sship/proxy.pac
```

`--pac` 接受本地文件路径或 http(s) URL。示例见
[examples/proxy.pac](/examples/proxy.pac)。

**内置规则：** `--mode pac` 不给 `--pac` 时使用内置 PAC —— 回环、RFC1918 私有网段、
链路本地、CGNAT、ULA 走直连，其余走隧道。内置规则来自 MIT 许可的
[ToyoDAdoubi/doubi](https://github.com/ToyoDAdoubi/doubi) `proxy.pac`（按 IP 网段判定，
与下面的注意点一致）。显式 `--pac` 永远优先。

**注意 —— 按 IP 而非域名：** 分流判定输入是目标 *IP*（DNS 经由隧道解析），
因此 PAC 规则应按 IP 书写（`isInNet` 等）。域名规则（对 `host` 做
`shExpMatch`）仅在客户端本地完成解析时才会命中。PAC 启动时加载或解析失败
会直接报错退出（不静默回退全局模式）；运行中单次判定失败时该连接走隧道
并记 warning。

### 打开本地浏览器，然后电脑上所有的流量都是通过 SSH server 访问的

### 支持多种协议

- TCP
- UDP

### 跨平台

- macOS
- Linux
- Windows
- Android（arm64 二进制可用于 [Termux](https://termux.dev)；sship Android
  App 使用 VpnService，无需 root）

## 以 systemd 服务运行

服务模板位于 [deploy/](/deploy)：`sship-server.service`（完全无特权，
`DynamicUser=yes`）与 `sship-client.service`（TUN 设备需要
`CAP_NET_ADMIN`，其余做了加固）。

```shell
# 在 server 上
sudo cp deploy/sship-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-server

# 在 client 上
sudo cp deploy/sship-client.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-client
```

模板假定二进制位于 `/usr/local/bin/sship`，配置位于
`/etc/sship/*.yaml`（从 [examples/](/examples) 复制）。两个 unit 均为
`Restart=on-failure`，client 在非零码退出前会清理 TUN/路由/DNS，重启是安全的。

Linux 上 client 会改写 `/etc/resolv.conf`，把 DNS 指向隧道 —— 这是有意为之。
改写采用原子方式（在 `/etc` 下写临时文件再 rename），因此 client unit 放行的
是整个 `/etc` 目录（`ReadWritePaths=/etc`），而不是单个文件；在
`ProtectSystem=strict` + `ProtectHome` 加固下其余路径仍然只读。server 配置由
`DynamicUser` 读取，因此 `/etc/sship/server.yaml` 需保持 root 所有、其他用户
可读（`0644`）。

## Android

Android App 支持运行 Android 8.0（API 26）或更高版本的 arm64 设备。
它通过 Android 的 `VpnService` API 创建 TUN 接口并接管路由，因此**无需
root**。首次连接前 Android 会显示 VPN 授权对话框；隧道运行期间会常驻前台
服务通知。

**按应用排除**：配置编辑器的 **Excluded apps** 选择器可以勾选已安装应用，
被排除的应用流量完全不经过 VPN（通过 `addDisallowedApplication`）。用于支付宝等
会检测 VPN 接口并弹出风险提示的金融类应用 —— 排除后它们恢复正常，不需要任何
PAC/IP 规则。

**每个配置的 IP 版本选择**：配置编辑器里有版本选择 —— `dual`（默认）、
`ipv4 only`、`ipv6 only`。如果网络的 IPv6 路径有问题（例如谷歌/必应这类双栈站点
打不开而纯 IPv4 站点正常），把该配置切到 **ipv4 only** 即可让 IPv4 走 VPN、
其余流量不受影响。

### 安装与连接

1. 从[发布页](https://github.com/wencaiwulue/sship/releases)下载
   `sship-app_<tag>.apk`，在 Android 提示时允许浏览器或文件管理器安装未知
   来源应用，然后安装 APK。发布页只上传已签名的 APK。
2. 打开 **Profiles → Add profile**，以 `host:port` 格式填写 SSH 服务器地址、
   用户名和 sship 服务器端口（默认 `56788`），并填写密码或点击
   **Import key file** 导入私钥。导入的私钥会复制到 App 私有存储。
3. 选择该配置，打开 **Connect** 并点击 **Connect**。在 Android 弹出的
   **VPN 连接请求**授权对话框中确认。状态变为 Connected 后，常驻通知中可点击
   **Disconnect** 断开连接。

配置的 **pac** 模式支持导入 PAC 文件（复制到 App 私有存储）或 HTTPS URL。请使用基于 IP 的规则：
`DIRECT` 连接绕过隧道（包括访问局域网），`PROXY` 连接经 SSH 服务器出口。
**Logs** 标签页显示 SSH 拨号、隧道建立、转发及重连失败等引擎日志。
每个连接周期最多尝试 **五次（含首次）**。主动发起连接时立即开始；运行中
断线后的重试采用 1 至 16 秒的指数退避。认证失败、拒绝或撤销 VPN 授权、连接
被拒绝，以及永久配置错误（SSH/mode/PAC/密钥设置无效、主机名无法解析、远端
DNS 仅有环回地址）会立即停止。其他临时故障在第五次失败后显示 Failed，等待
手动重试。

SSH 密码和导入的私钥保存在 App 私有存储中，而不是硬件支持的密钥库。能够
在已解锁或已被入侵的设备上读取这些数据的人，可以恢复凭据；这与 CLI 明文
`0600` YAML 文件的静态凭据暴露属于同一类别，不能抵御设备失陷。整个 App 均
禁用 Android 云备份和设备间迁移（`android:allowBackup="false"`），因此配置、
密码、PAC 文件和私钥绝不会通过这些机制被复制。

真机发布验证请按
[Android 冒烟检查清单](docs/android-smoke-checklist.md)执行。

### 构建并签名 release APK

贡献者需要 Go 1.26、Java 17、Gradle 8.12，以及带 NDK 的 Android SDK。
`go.mod` 的 tool 指令固定了 gomobile 与 gobind 版本。先将固定版本的 gobind
放入 `PATH`，再构建 AAR 以及 debug、release APK：

```shell
mkdir -p "$(go env GOPATH)/bin"
go build -o "$(go env GOPATH)/bin/gobind" golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"
make android
```

要在本地生成可安装的 release APK，请将密钥库放在
`android/release.keystore`，并创建 `android/keystore.properties`：

```properties
storeFile=release.keystore
storePassword=<密钥库密码>
keyAlias=<密钥别名>
keyPassword=<密钥密码>
```

两个签名文件均已被 gitignore。存在该配置时，`make android` 会生成已签名的
`android/app/build/outputs/apk/release/app-release.apk`。没有该配置时，输出为
`app-release-unsigned.apk`，它只用于构建检查，**无法安装**。

CI 签名需要配置以下四个仓库 secrets：`ANDROID_KEYSTORE`（base64 编码的
密钥库）、`ANDROID_KEYSTORE_PASSWORD`、`ANDROID_KEY_ALIAS` 和
`ANDROID_KEY_PASSWORD`。存在密钥库 secret 时，Android workflow 会签名。
发布上传 workflow 将已签名的 APK 命名为 `sship-app_<tag>.apk`；未配置签名
secrets 时，它会记录提示并跳过上传，不会发布无法安装的未签名产物。

## 安全性

### SSH 主机密钥校验

CLI 默认根据 `~/.ssh/known_hosts` 校验服务器主机密钥；可通过
`--known-hosts-path`（YAML：`known-hosts-path`）指定其他文件。如果主机已在
文件中，密钥发生变化会直接报错并拒绝连接。如果主机不在文件中，v1.2 为保持
兼容会接受连接，但记录包含 SHA256 指纹的警告。要固定未知主机的密钥，请先通过
可信渠道核对指纹，再用 `ssh-keyscan` 添加记录（例如：
`ssh-keyscan -p 22 example.com >> ~/.ssh/known_hosts`）。

`--insecure-skip-host-key-check`（YAML：
`insecure-skip-host-key-check: true`）可恢复旧版本接受任意主机密钥的行为。
这会失去对服务器冒充和中间人攻击的防护，仅在明确理解风险时使用。

Android App 使用按 profile 保存的 TOFU（首次使用信任）：首次成功连接后，会把
服务器的 SHA256 指纹存入 profile，后续连接必须提供相同密钥。密钥变化时会报
“host key changed” 错误。如果确实更换了服务器密钥，请打开
**Profiles → Edit**，点击 **Clear host key pin**，保存后重新连接以信任新密钥。
与所有 TOFU 机制一样，首次连接应在可信网络中进行，或独立核对显示的指纹。

### IPv6 能力探测（隐私说明）

每次连接时，引擎会通过 SSH 连接从服务器向两家公共 DNS 服务
（`[2001:4860:4860::8888]:443` Google、`[2606:4700:4700::1111]:443`
Cloudflare）各发起一次短暂的 TCP 连接，用于探测服务器的 IPv6 能力
（这就是双栈会话在服务器没有 IPv6 时能自动降级为 IPv4-only 的机制）。
这意味着每次连接时服务器的 IP 对这两家公共服务可见；不会向它们发送任何用户流量。

## 开发与测试

```shell
go test ./...    # 单元测试
make test-e2e    # A 档 e2e：docker-compose（sshd + httpbin），无需 root
```

B 档冒烟测试（`make smoke-test`）会运行真实 client，创建 TUN 设备并把真实
流量送进隧道。需要 `sudo` 和一台真实的 SSH server：

```shell
SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_PASSWORD=xxx make smoke-test
# 或者：SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_KEYFILE=~/.ssh/id_rsa make smoke-test
```

注意：该测试断言隧道建立后公网出口 IP 发生变化。当测试机与 SSH server
共用同一公网出口 IP 时（例如都在同一个 NAT/办公网出口后面），该断言可能
误报失败 —— 隧道实际是通的，只是 IP 没变。

`make smoke-linux` 是自动化的 Linux 版本：在特权 docker 容器内（分配真实内核
TUN 设备 `/dev/net/tun`）运行同样的真实 client 测试，因此 Linux 的
TUN/路由/resolv.conf 代码路径可以在 CI 中验证，无需物理 Linux 机器。上面的
`make smoke-test` 仍然是对接真实外部 SSH server 的验证方式。

## 架构

架构可以从这里找到 [这里](/docs/zh/Architecture.md).

## Roadmap

- 每个 release 都提供 Android（arm64）二进制和无需 root 的 VpnService App
  （[issue #15](https://github.com/wencaiwulue/sship/issues/15)）；用法见上文
  [Android](#android)。
- yamux 之上的传输层进一步优化：流池化、流优先级。
