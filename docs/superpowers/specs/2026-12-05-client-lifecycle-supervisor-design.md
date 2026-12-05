# 客户端生命周期监督者模型设计

日期：2026-12-05
仓库：github.com/wencaiwulue/sship
状态：设计已确认，待实施计划

## 已确认的决策

- 从资源生命周期管理视角分阶段重构全仓库，而不是只修复单个泄漏点。
- 主要组件采用**监督者模型**：命令邮箱、单一事件循环、受跟踪 worker 和子 actor 监督。
- 所有 `Close`/`Stop` 最终统一为**同步、幂等、可并发调用**的关闭语义。
- 已确认的缺陷随对应迁移阶段修复，不单独进行前置安全修复。
- 全仓库工作拆成多份 spec；本文是第一份，覆盖公共监督者基础设施、客户端 Engine、客户端 TCP/UDP flow、TUN pump、CLI 及最小移动端适配。

## 背景与现状问题

当前客户端生命周期分散在 `pkg/client`、`pkg/engine`、`pkg/netstack`、`pkg/tun` 和 `pkg/mobile`：

- `pkg/client/client.go` 通过多组 defer 分别清理 DNS、TUN connection、listener 和 Engine；上下文取消分支调用异步 `Stop` 后立即进入这些清理步骤。
- `pkg/engine/engine.go` 的 `Close` 在 Start 后是 no-op；`Done` 只表示主要关闭步骤完成，不等待 `stack.Wait`、TUN pumps 或每条 flow 的 goroutine。
- `pkg/netstack/forwarder.go` 使用 `context.Background()` 创建 flow，Engine 的 tunnel dialer 忽略传入上下文，主动停止不能直接取消 flow 建立过程。
- `pkg/tun/tunendpoint.go` 的 `Wait` 不等待 pumps；TUN read 只能依赖设备关闭来解除阻塞。
- `pkg/mobile/mobile.go` 另设 Done watcher 关闭 TUN FD，使 Engine 与移动端分别承担同一会话的部分清理责任。
- `pkg/server/server.go` 只通过 listener 响应取消，已有 session/stream 不受监督；该问题由后续 server spec 处理。
- TUN 构造失败、listener 未 Accept、精确 DNS 恢复和 Android 提前返回等问题分别由后续平台与 Android spec 处理。

这些模型的共同问题不是缺少单个 `Close`，而是完成信号、资源所有权和 goroutine 退出之间没有统一契约。

## 目标

1. 为每个客户端会话建立单一监督者和明确的父子生命周期。
2. 任一启动步骤失败后，在返回错误前完成已创建资源的回滚。
3. 主动关闭、上下文取消、隧道死亡、TUN 死亡和 worker panic 都汇聚到同一关闭路径。
4. `Close` 返回及 `Done` 关闭时，owned 连接/FD 已关闭，子 actor 已终止，自有 goroutine 已全部退出。
5. 保留现有协议帧、PAC 分流、正常 TCP half-close、UDP idle、重连次数和退避策略。
6. 让 CLI 与移动端共享同一个核心生命周期，不再各自拼接资源清理。

## 非目标

- 不引入通用运行时资源注册表或全仓库 god object。
- 不修改 SSH/yamux 线上协议、代理头和 UDP 数据帧格式。
- 不为正常 TCP 响应增加总时长限制；只有管理性关闭才强制中断 flow。
- 本文不详细设计 server 监督、平台路由/DNS 事务或完整 Android 状态机；它们必须复用本文契约，并在各自 spec 中展开。
- 不为了模型统一而把 gVisor、yamux 等第三方内部 goroutine 包装成业务 actor；第三方生命周期通过其 `Close`/`Wait` 契约与本项目监督边界衔接。

## 全仓库迁移路线

| 阶段 | 范围 | 本文是否详细覆盖 |
|---|---|---|
| 1 | 公共生命周期契约、客户端 Engine/DataPlane/flow/TUN、CLI、最小移动端适配 | 是 |
| 2 | Server、session、stream actor，取消后关闭已有连接并等待退出 | 否，独立 spec |
| 3 | TUN 构造回滚、listener 所有权、路由/DNS 精确快照与恢复 | 否，独立 spec |
| 4 | Android connect/stop/replace/revoke/destroy 串行状态机 | 否，独立 spec |
| 5 | 删除遗留异步别名，执行全仓库竞态、泄漏和跨平台验收 | 否，收尾计划 |

阶段 1 必须包含客户端 flow，而不能只修改 Engine 外层；否则严格的 `Done` 语义无法实现。

## 总体架构

```text
CLI Connect / mobile facade
            │
            ▼
     Engine supervisor
      │     │      │       │
      ▼     ▼      ▼       ▼
 Transport DataPlane TUN   NetworkGuard
 actor     actor     actor  （CLI DNS/路由；Android no-op）
            │
            ├── TCP flow actor ── two tracked copiers
            ├── UDP flow actor ── tracked datagram workers
            └── ...动态创建、关闭并注销
```

### `internal/lifecycle`

新增内部基础包，提供最小监督能力，不包含网络业务：

- actor 的命令邮箱与完成信号支撑；
- 受跟踪 worker 的启动、取消和 join；
- 子 actor 注册、注销和关闭；
- panic 捕获并转换为致命事件；
- 一次性结果保存及并发关闭者等待；
- 共享生命周期契约测试所依赖的 fake/test helpers。

业务 actor 自己定义命令和状态，不通过 interface 断言暴露内部资源。事件循环是唯一可以修改生命周期状态和子 actor 集合的执行点。自有代码不得启动未登记 goroutine；第三方内部 goroutine 由对应第三方 `Wait` 或等价完成机制覆盖。

### Engine

Engine 是一次客户端会话的根监督者，负责：

- Prepare 期间的 SSH、远程服务安装、远程 DNS 读取、IPv6 探测、PAC 加载和 yamux 建立；
- Start 期间的 DataPlane、TUN pumps 和平台网络资源接管；
- 运行期间接收 Transport/TUN 的致命事件；
- 关闭期间执行统一取消、资源关闭和全量 join。

普通 flow 失败只终止该 flow，不向上关闭整个 Engine。Transport 或 TUN 的致命失败会终止会话。

### Transport actor

Transport 拥有 SSH client、direct-tcpip channel 和 yamux session。Prepare 的阻塞网络操作在受监督 worker 中执行，事件循环仍能接收 Close。

- 所有可取消操作接收 Prepare/session 上下文。
- PAC URL 加载改为上下文感知，默认总超时为 30 秒（包含连接、响应头和 body 读取），不再使用无超时的裸 HTTP GET；测试通过注入 client/clock 使用更短超时。
- 建立 yamux 失败时关闭对应 channel；Transport 关闭时同时解除 SSH/yamux 上的阻塞。
- yamux `Open` 不通过额外未跟踪 goroutine 模拟 context；关闭 session 负责解除其阻塞。

### DataPlane 与 flow actors

DataPlane 拥有 gVisor stack，并跟踪所有客户端 TCP/UDP flow actors。

- 不再使用 `context.Background()` 建立 flow。
- Router、DirectDialer 和 TunnelDialer 均接收 flow 上下文；内置直连使用 `net.Dialer.DialContext`。
- flow actor 拥有本地 endpoint、远端连接和 copier/datagram workers。
- flow 正常结束时保留现有 TCP half-close 和 UDP idle 行为。
- Engine 关闭时，DataPlane 拒绝新 flow，取消建立中的 dial，关闭活动 flow，并等待所有 copier/datagram worker 退出。
- gVisor 回调创建的 handler 必须立即向 DataPlane 注册；stack 关闭与 `Wait` 用于收敛第三方内部工作。

### TUN actor

TUN actor 拥有设备 connection/FD 及 read/write pumps。

- 所有权从 Start 转移到 Engine 后，CLI/mobile 不再单独关闭该设备。
- `Close` 先通过 Engine 的统一顺序关闭设备以解除 read 阻塞，再等待两个 pumps 退出。
- `Wait` 不再是空操作；设备关闭和 pump 退出都是完成条件。
- Android `detachFd` 后仍由 Go 消费原始 FD，但最终关闭点收敛到 Engine，不再依赖独立 Done watcher。

### NetworkGuard

`NetworkGuard` 表示已应用的平台网络修改，核心只依赖同步 `Restore() error`：

- CLI guard 包含当前 DNS/路由清理逻辑；阶段 3 再替换为精确快照与事务恢复。
- Android 传入 no-op guard，因为 DNS、路由和 app exclusion 属于 `VpnService.Builder`。
- Restore 在 TUN 接口仍存在时执行；即使 Restore 失败也继续关闭 TUN 和其他资源。

## 状态机与统一契约

```text
New ──Prepare成功──▶ Prepared ──Start成功──▶ Running
 │                   │                       │
 │                   │                       ├─致命事件─┐
 │                   │                       │          │
 │                   │                       ▼          ▼
 │                   │                     Closing ◀──Close
 │                   │                       │
 ├─Prepare/Start失败─┴───────────────────────┤
 │                                           ▼
 └──────────────Close────────────────────▶ Closed
```

- `Closing`/`Closed` 不接受 Prepare、Start 或新 flow。
- Prepare/Start 失败进入 Closing，完成回滚后进入 Closed；同一实例不能重试或复用。
- Close 后实例保持 terminal；重连创建新 Engine。
- Close 可在 New、Prepare 中、Prepared、Start 中、Running 或已经 Closed 时调用。
- 重复和并发 Close 等待同一个完成信号，返回同一份稳定结果，不重复执行资源操作。
- 命令 channel 不主动关闭，避免发送方与关闭方之间出现 `send on closed channel`。
- actor 内部致命事件直接调用内部 shutdown；不得在自身事件循环中调用公开 Close 并等待自己。
- 终止/断开回调只在完整关闭后发送，避免回调重入时看到半关闭状态；连接成功回调仍在 Start 成功后发送，并且必须先于断开回调。

## 公开接口

核心 Go API 固定为以下签名和语义：

```go
Prepare(ctx, cfg, protector) (Info, error)
Start(Runtime) error
Close() error
Wait() error
Done() <-chan struct{}
```

### Info 与 Runtime

```go
type Info struct {
    DNSServers []string
    RemoteIPv6 bool
}

type Runtime struct {
    TUN         net.Conn
    Network     NetworkGuard
    OnDNSAnswer func([]byte)
}
```

- `Info` 是 Prepare 成功后的不可变快照；DNSServers 返回副本。
- Runtime 将 DNS-answer 回调从 Engine 可变字段移入启动参数。
- 第一次 Start 调用即转移 TUN 和 NetworkGuard 所有权，包括后续启动失败的路径；调用方不得再清理这些资源。
- Start 的状态/参数校验失败同样由该次调用清理传入 Runtime，避免错误路径产生模糊所有权。
- Start 是非法的重复操作并返回错误；调用方不得把同一份 Runtime 重复传给 Start。重复调用若传入新 Runtime，新 Runtime 仍由调用方拥有，Engine 不关闭正在运行的资源。
- Done 从 New 起即为非 nil channel；Wait 与 Close 等待同一终止点。

### Close、Wait 与结果

每个 Engine 保存 terminal cause 和 cleanup error：

- 用户主动 Close 的 terminal cause 为 nil。
- 隧道死亡、TUN 死亡、Prepare/Start 失败和 worker panic 记录为 terminal cause。
- 所有清理步骤继续执行，cleanup error 使用 `errors.Join` 聚合。
- Wait 和 Close 返回 terminal cause 与 cleanup error 的稳定组合；原始原因不能被清理错误覆盖。
- Close 不设置隐式超时。所有内部 dial 必须可取消，所有阻塞 Read/Open 必须有由 Close 触发的解锁路径。
- CLI 收到上下文取消时调用同步 Close；Connect 保持返回该上下文错误，并在有关闭错误时与其 join。
- 非预期终止通过 Wait 返回；Done 只承担完成通知，不再单独传递 error 值。

## 启动与运行数据流

1. CLI/mobile 创建新 Engine。
2. Prepare 将工作交给受监督 worker，依次完成 SSH、可选 server install、远程 DNS、IPv6 probe、router/PAC 和 yamux。
3. Prepare 成功发布 Info；失败则关闭本次所有资源后返回。
4. CLI 根据 Info 处理 IP stack 降级/拒绝、创建 TUN 和 NetworkGuard；Android 根据 Info 配置 Builder 并 detach FD。
5. 第一次 Start 接管 Runtime，创建 DataPlane 与 TUN actor，注册协议 handler 并进入 Running。
6. Start 任一步骤失败均执行完整关闭后返回错误。
7. Running 中 TUN 数据经 gVisor 交给 flow actor；flow 选择 DIRECT 或 tunnel，并由对应 actor 管理到结束。

## 同步关闭顺序

1. Engine 标记 Closing，DataPlane 停止接收新 flow。
2. 取消 session/flow/dial 上下文。
3. 关闭 gVisor stack、yamux 和 SSH，解除 endpoint、stream、Open 和 SSH I/O 阻塞。
4. 关闭并等待全部 flow actors 及其 copier/datagram workers。
5. 执行 NetworkGuard.Restore；此步骤发生在 TUN 设备仍存在时。
6. 关闭 TUN connection/FD，解除 read pump。
7. 等待 TUN pumps、stack worker、Prepare/Start worker 和其余自有 worker 退出。
8. 保存最终结果，关闭 Done；此后 Close/Wait 立即返回相同结果。

关闭不再依赖正常 EOF，也不等待 UDP idle timeout。某个步骤返回错误只记录并聚合，不中止后续步骤。

## CLI 与移动端适配

### CLI

`pkg/client.Connect` 保留配置解释、TUN 参数构造和日志职责，但不再用多组 defer 拼接运行期清理：

- Prepare 前/失败路径只保留根 Engine 的兜底 Close。
- TUN listener 在 Accept 后立即关闭；其单设备排队所有权缺陷由阶段 3 完整处理。
- Runtime 交给第一次 Start 后，删除 TUN 和 DNS 的独立 defer。
- 上下文取消和 Done 两条路径都等待 Engine 完整关闭。

### Go mobile 与最小 Android 调用点

- mobile facade 使用 Prepare 返回的 Info，不再调用无同步保障的 getter。
- `Stop() error` 同步委托核心 Close；mobile facade 串行发布事件，OnConnected 在 Start 成功后发送且先于 OnDisconnected，OnDisconnected 只在 Done 后触发。
- 删除 mobile 自己的 TUN Done-watcher close，避免与 Engine 双重所有权。
- Android 调用点必须将阻塞 Stop 放到专用 executor；不得阻塞 UI main thread。
- 本阶段只做保持编译和避免主线程阻塞所需的最小 Kotlin 调整；连接替换、撤销和销毁的完整串行状态机属于阶段 4。
- Android IPv6-only 提前返回造成的 prepared Engine 泄漏在阶段 4 与该状态机一起修复；阶段 1 不宣称修复该问题。

## 错误处理

| 场景 | 行为 |
|---|---|
| Prepare 网络/配置错误 | 取消剩余启动工作，完整关闭后返回；实例 terminal |
| Close 与 Prepare 并发 | 取消 Prepare；Prepare 与 Close 都在清理完成后返回 |
| Start 创建 stack/TUN pump 失败 | Engine 清理整个 Runtime 和 Transport 后返回 |
| 单 flow dial/copy 失败 | 只关闭该 flow 并注销，不影响其他 flow |
| yamux/SSH/TUN 致命错误 | Engine 自动进入统一关闭，Wait 返回原始原因 |
| worker panic | recover 为 fatal event，记录堆栈并统一关闭 |
| DNS/路由 Restore 失败 | 聚合错误，继续关闭 TUN 和等待 worker |
| 重复/并发 Close | 等待同一结果，不重复操作资源 |
| actor 内 fatal callback | 内部 shutdown，禁止自等待 |

## 测试设计

### 共享生命周期契约

对监督者及主要 actor 使用表驱动契约测试：

- New/Prepared/Running/Closed 各状态关闭；
- Prepare 中和 Start 中关闭；
- Prepare/Start 每一步失败后的回滚；
- fatal child event 和 worker panic；
- 重复 Close、并发 Close、Close 后 Wait；
- Closing 后拒绝 Prepare/Start/new flow；
- Done 只在全部资源与 worker 完成后关闭。

### 可控资源与顺序测试

使用 fake connection、device、dialer、router 和 guard：

- fake Read/dial/Open 可阻塞，并只在 context cancel 或 Close 后退出；
- 记录 Transport、flow、NetworkGuard、TUN 的关闭顺序；
- 断言 Close 不提前返回，重复调用不增加 Close 次数；
- 断言清理错误全部保留且 fatal cause 不丢失；
- 覆盖 PAC URL 请求取消和有限超时；
- 覆盖 TUN read 解锁、两个 copier/datagram worker join 和 stack Wait。

### 回归与泄漏检测

- 保留并更新现有 TCP half-close、delayed response、UDP idle、DNS-answer、Engine link/tunnel death 和 mobile FD 测试。
- 引入 `go.uber.org/goleak` 作为测试依赖，在 lifecycle、client flow 和 Engine 的关键用例中做定向检测；只允许窄范围豁免已知第三方常驻 goroutine，不得用宽泛过滤掩盖项目自身泄漏。
- 执行 `go test -race ./...`。
- 执行 `make test-e2e`，验证真实 SSH/yamux 数据面。
- 执行 Android Go binding、Gradle 单元测试和 APK 构建，验证接口迁移。
- 阶段 1 不声称覆盖 server 活动连接关闭、跨平台 TUN 构造失败或 Android 完整真机生命周期；这些由后续阶段验收。

## 阶段 1 完成标准

- 客户端核心不存在未登记的自有 goroutine。
- Engine 的 Close、Wait、Done 满足本文严格完成语义。
- CLI 上下文取消后，Connect 返回时核心资源与 worker 已全部回收。
- 客户端活动 flow 和建立中的 flow 都能被同步关闭。
- TUN FD 只有一个运行期 owner，CLI/mobile 不再与 Engine 竞争关闭。
- 所有现有非生命周期网络行为保持兼容。
- 上述单元、竞态、e2e 和 Android 构建检查通过，或明确记录未执行项及原因。
