# SSHIP 架构

SSHIP 是基于 SSH 隧道 + gVisor 用户态网络栈的 VPN。
客户端在用户态终结 TCP/UDP，服务端作为出口；两者之间的传输是承载在 SSH
连接之上的单条多路复用通道。

## 包结构

```
sship/
├── cmd/sship/              # CLI 入口
│   ├── main.go
│   └── cmds/                # client/server/version 命令，仅 flag 绑定
├── pkg/
│   ├── config/              # YAML 配置加载、优先级合并、校验
│   ├── ssh/                 # 拨号、认证、跳板、远程执行
│   ├── tun/                 # TUN 创建、路由、wintun（Windows）
│   ├── netstack/            # gVisor 栈、TCP/UDP 转发、yamux 传输
│   ├── client/              # 客户端编排：组装 ssh + tun + netstack
│   ├── server/              # 服务端编排：yamux accept、出口拨号
│   ├── dns/                 # 三平台 DNS 处理 + resolv.conf 解析器
│   └── mode/                # 分流（global / pac）
├── internal/lifecycle/      # 受监督 actor、子资源清理与完成同步
├── deploy/                  # systemd 模板
├── examples/                # client.yaml、server.yaml、proxy.pac
└── e2e/                     # docker-compose（sshd + httpbin）+ e2e 测试
```

## 数据流

### 全局模式（基础路径）

客户端通过 sshd 打通一条到 sship server 进程的数据通道：

```
SSH 连上后，客户端 ssh.Client.Dial("tcp", "127.0.0.1:56788")
  —— 一条 direct-tcpip channel，落地到 server 的环回监听端口
    ├─ 客户端在该连接之上跑 yamux.Client
    └─ 服务端 accept 该连接后跑 yamux.Server
  （普通 sshd 不支持自定义 channel 类型，故经由 direct-tcpip 到环回监听；
    部署仍只需一个 sshd 账号；server 只监听 127.0.0.1，
    安全边界 = sshd 认证）

每条新 TCP 流：
  gVisor netstack（客户端，终结 TCP/UDP）收到新连接
  → 开 yamux stream（发帧，零网络往返）
  → 首字节协议标识（0x01=TCP / 0x02=UDP）+ 代理信息（目标 host:port）
  → 双向 pipe
  → 服务端 accept stream → 按协议字节分发 → ReadProxyInfo → 直拨目标

UDP：
  独立 yamux stream（协议字节 0x02），报文带 2 字节长度前缀（显式分帧）
  修复旧 bug：此前 UDP 数据在 TCP 流上无分帧，相邻报文可能粘连
```

yamux stream 实现 `net.Conn`，服务端"解析代理信息 + 双向 pipe"的逻辑不变，
只是 accept 来源从两个 `net.Listener` 换成一个 `yamux.Session`。

### PAC 模式

客户端 gVisor 在每条新连接建立时即拿到目标地址（即发给服务端的代理信息），
这是分流的天然决策点，隧道协议无需改动：

```
新连接 → 取目标 host:port
  ├─ PAC(host) == DIRECT → 客户端本机直拨目标，本地 pipe（不走 SSH）
  └─ PAC(host) == PROXY  → 走 yamux 隧道路径（同全局模式）
```

UDP 按同样 host 规则决策，DIRECT 的 UDP 由客户端本机直发。

PAC 判定输入是目标 **IP**（DNS 经由隧道解析），因此 PAC 规则应按 IP 书写 ——
域名规则仅在客户端本地完成解析时才会命中。参见
[examples/proxy.pac](/examples/proxy.pac)。

PAC 启动时解析失败 → 报错退出（不静默回退全局）；运行中单次判定失败 →
该连接走隧道并记 warning。

### 受监督的生命周期清理

Prepare/Start 工作协程由同一个 Engine actor 监督。Close 停止接收新流、取消拨号、
关闭网络栈和传输层、等待所有流退出、恢复 NetworkGuard、关闭 TUN，随后等待
TUN/网络栈工作协程退出。Done 和 Connect 只在该序列完成后返回。正常 TCP 半关闭
行为保持不变。
