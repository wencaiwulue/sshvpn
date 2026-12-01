# sship Android App（VpnService 免 root 版）设计文档

日期：2026-12-01
仓库：github.com/wencaiwulue/sship（monorepo，本子项目新增 `android/` 与 `pkg/engine`、`pkg/mobile`）
前置：v1.1.1（传输层已与 TUN 解耦）；对应 roadmap 项与 issue #15 的后续

## 目标

做一个免 root 的 Android App：通过 VpnService 拿到系统分配的 TUN fd，内嵌 sship Go 引擎（gomobile aar），把设备流量经 SSH 隧道送至远端网络。

用户确认的关键决策：

- 形态：**完整 App**（gomobile aar 内嵌引擎），非薄壳/子进程
- 代码位置：**同仓 monorepo**（`android/` Gradle 工程 + Go 侧绑定包）
- 分发：**GitHub release 侧载 APK**（不上 Play；架构上不主动踩 Play 政策红线）
- 首版功能面：**较完整** —— 多服务器配置（可切换）、状态页、global/PAC 模式、日志查看
- 引擎边界：**窄 Go API + Kotlin 主导**（WireGuard Android 模式）

不做（YAGNI）：

- 分应用代理（Builder 的 per-app 是系统级功能，系统设置里已有，App 不重复造）
- extra-cidr（Android 全隧道无意义）
- 其它协议 / 批量导入 / 自动测速
- 模拟器 connectedTest 进 CI（VpnService 授权弹窗交互在 CI 上 flaky；v1 以真机冒烟清单代替，如实记录）

## 架构与代码布局

```
sship/
├── pkg/
│   ├── engine/               # 新：从 pkg/client 拆出的引擎核心
│   │   ├── engine.go         #   Prepare(cfg, protector)：SSH拨号+取远端DNS+建yamux会话
│   │   ├── run.go            #   Start(fd)：TUN端点+gVisor栈+转发器；Stop/Status
│   │   ├── protect.go        #   SocketProtector 接口 + 受保护 dialer（防回环）
│   │   └── engine_test.go
│   ├── mobile/               # 新：gomobile 绑定层（唯一暴露给 Kotlin 的面）
│   │   └── mobile.go         #   MobileConfig、Engine facade、SocketProtector/EventListener
│   ├── client/               # CLI 编排：tun.Listener 建设备 → engine.Run（CLI 行为零变化）
│   └── （netstack/ssh/tun/mode/config 不动）
├── android/                  # 新：Gradle 工程
│   ├── app/                  #   Compose UI + VpnService + 前台服务 + profiles.json 存储
│   ├── gradle/…
│   └── libs/sship.aar        #   make android 产物（gomobile bind）
├── Makefile                  # + android 目标
└── .github/workflows/…       # + Android 构建任务
```

职责边界：

| 单元 | 职责 | 依赖 |
|---|---|---|
| `pkg/engine` | 隧道全部数据面；不知道 TUN 从哪来、DNS 怎么设 | netstack/ssh/mode |
| `pkg/mobile` | gomobile 绑定胶水：`MobileConfig`（简单字段）、`Engine` facade、事件接口 | engine |
| `android/app` | UI、配置存储、VpnService 生命周期、前台通知、fd/protect 接线 | sship.aar |
| `pkg/client` | CLI 薄引导：tun.Listener → engine.Run；行为与 v1.1.x 完全一致 | engine |

CLI 零行为变化：`pkg/client.Connect` 重构为"创建 TUN → 注入 engine"，命令行用户无感。

## 启动生命周期（两阶段）

VpnService.Builder 需要在 establish 之前拿到远端 DNS，因此引擎分两阶段：

```
Kotlin: VpnService.onStartCommand
  ① engine.Prepare(cfg, protector)
       SSH 拨号（socket 经 protect 排除回环）
       读远端 /etc/resolv.conf → 返回 DNS 服务器列表
       建 yamux 会话（数据通道就绪，尚无 TUN）
  ② Kotlin 配置 Builder：
       setDnsServer(远端 DNS)；addRoute 0.0.0.0/0 + ::/0
       addDisallowedApplication(自己)
       establish() → fd
  ③ engine.Start(fd)
       wireguard/tun CreateTUNFromFileDescriptor(fd)
       → TunEndpoint → gVisor 栈 → TCP/UDP 转发器
       → EventListener.OnConnected
```

## 防回环（关键正确性约束）

App 自己的 socket 默认会被路由进自己的 VPN 形成回环。三层防护：

1. 引擎所有**不该走 VPN 的 socket** 经受保护 dialer 建立：

```go
type SocketProtector interface { Protect(fd int) error }  // Kotlin 实现 = VpnService.protect(fd)
```

   `net.Dialer.Control` 钩子在每个 socket 建立时调 `Protect(fd)`。覆盖：**SSH 隧道连接**、**PAC DIRECT 直连（TCP 与 UDP）**。
2. Builder `addDisallowedApplication(自身包名)` 双保险 —— 即使 protect 漏调，流量走物理网络而非回环。
3. 测试断言：fake SocketProtector 记录被调的 fd 集合，SSH 拨号与 DIRECT 直连必须命中。

## 全隧道取舍

- 路由由 Builder 一次性 `0.0.0.0/0 + ::/0`；**DNS 答案 /32 钉扎（newDNSAnswerRouter）在 Android 不装配**（全部流量本就进隧道）。
- PAC 分流依然生效：DIRECT = 受保护 dialer 直连物理网络。
- DNS 由 Builder.setDnsServer 配置（远端 DNS 列表来自 Prepare），引擎在 Android 跳过 pkg/dns 平台处理。注意构建标签：现 `dns_linux.go` 因 android 满足 linux 标签会被编入 —— 需改为 `//go:build linux && !android`（CLI 行为不变，android 由 Builder 管）。

## App 功能设计

- **技术栈**：Kotlin + Jetpack Compose（Material 3），单 module，手动依赖注入；`minSdk 26`、`targetSdk 35`
- **四个界面**：
  1. 连接页：当前配置卡片 + 连接开关；状态机 `断开/准备中(SSH)/连接中(VPN)/已连接/重连中(第n次)/失败(原因)`；连接时长
  2. 配置列表：多服务器配置增删改、切换默认；认证 = 密码或密钥文件（SAF 导入，复制进 App 私有目录）
  3. 设置：模式 global/PAC、PAC 来源（文件/URL）、高级端口（默认 56788）
  4. 日志：引擎 + App 内存环形缓冲（最近 2000 条），复制/分享；logrus hook 双写 logcat 与环形缓冲
- **配置存储**：`filesDir/profiles.json`（App 私有目录，SELinux 沙箱即边界，WireGuard Android 同款；Jetpack Security 已废弃不引入）。威胁模型如实记录：已解锁设备/root 攻击者可读 SSH 凭据，与 CLI 0600 yaml 同级
- **系统集成**：前台服务（`specialUse|connectedDevice`）+ 常驻通知（状态 + 断开按钮）；权限 `INTERNET`、`FOREGROUND_SERVICE`、`POST_NOTIFICATIONS`（API 33+ 运行时申请）；文件全走 SAF，零存储权限；支持系统"始终开启 VPN"

## 错误处理

| 场景 | 行为 |
|---|---|
| SSH 认证失败 / 不可达 | 不进重连循环；UI 显示分类可读原因（密码错/无法连接/解析失败 —— 复用 pkg/ssh 错误 sentinel 映射） |
| 用户拒绝 VPN 授权 | 停止 + 引导文案 |
| 运行中断线（keepalive） | 指数退避重连 1s→16s，最多 5 次后转"失败待手动" |
| 引擎 panic | goroutine 顶层 recover → `OnDisconnected(err)`，绝不崩 App |

## 测试

- Go 新增：`pkg/engine` 单测（fake SocketProtector 断言 protect 命中；本地 sshd 复用 e2e compose 模式测 Prepare/Start 全链路；受保护 dialer Control 钩子专测）
- Go 复用：现有 netstack/ssh/server 单测 + e2e 继续盖传输层，零重写
- Android CI 门：`gradle assembleDebug + assembleRelease + lint` 必须绿
- 真机冒烟：文档化清单（安装、连接、断开、重连、PAC、断线恢复），v1 手动执行并记录

## CI 与发布

- `make android` = `gomobile bind`（仅 arm64-v8a；aar 进 `android/app/libs/`）+ `gradle assembleRelease`
- CI 新增 Android 任务（ubuntu runner 自带 Android SDK + Go）
- **APK 签名**：release keystore 由仓库所有者生成后存 GitHub secrets（base64 + 密码），CI 签名；未配置 secrets 时 CI 仅构建验证，APK 由 `make android` 本地构建（gradle 读本地 keystore 属性）。侧载必须签名，此路径为一等公民
- 发布产物：`sship-app_<tag>.apk` 挂到 release（upload_release.yml 新增 android-apk job，随 tag 触发）；App `versionName` 跟随 git tag
