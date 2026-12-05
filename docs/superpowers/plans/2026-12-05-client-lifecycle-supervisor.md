# Client Lifecycle Supervisor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Refactor the client VPN session into supervised actors with synchronous, idempotent close and completion reported only after all owned resources and goroutines have stopped.

**Architecture:** Add a small internal actor runtime, then build client TCP/UDP flow actors under a flow supervisor. Make Engine the root supervisor for transport, data plane, TUN and NetworkGuard; migrate CLI, gomobile and the minimum Android call sites to the new `Prepare`/`Start(Runtime)`/`Close`/`Wait`/`Done` contract.

**Tech Stack:** Go 1.26.3, `context`, `sync`, `errors.Join`, gVisor, yamux, gopac, goleak, Kotlin coroutines, Android VpnService.

## Global Constraints

- Implement `docs/superpowers/specs/2026-12-05-client-lifecycle-supervisor-design.md`; do not expand into server/session supervision, platform TUN constructor rollback, exact DNS snapshots, or the full Android state machine.
- Every public core `Close` and mobile `Stop` is synchronous, idempotent and safe for concurrent callers.
- `Done() <-chan struct{}` is non-nil from `New`; it closes only after owned connections/FDs, child actors and owned goroutines have finished.
- Core API is exactly `Prepare(ctx, cfg, protector) (Info, error)`, `Start(Runtime) error`, `Close() error`, `Wait() error`, `Done() <-chan struct{}`; one Engine is one terminal session.
- The first `Start` consumes its Runtime on every return path. A repeated Start returns an error and leaves a newly supplied Runtime with the caller; never pass the same Runtime twice.
- Preserve SSH/yamux wire formats, PAC decisions, normal TCP half-close, UDP idle behavior, five-attempt Android reconnect and 1s→16s backoff.
- PAC HTTP loading uses a 30s total client timeout and the Prepare context.
- Close has no implicit timeout: every owned dial must be cancellable and every blocking Read/Open must have a close-driven unblock path.
- Continue every cleanup step after an error; use `errors.Join` without replacing the terminal cause.
- Do not close actor command channels. Actor-owned state is mutated only by its event loop; new/refactored actor workers use `internal/lifecycle`. Existing low-level `ownedSSHConn` watchers remain valid because SSH Close joins them; do not rewrite that package in this phase.
- Normal per-flow failure never terminates Engine. Transport/TUN failure and worker panic terminate the whole session.
- `OnConnected` follows successful Start and precedes `OnDisconnected`; `OnDisconnected` is sent only after Done.
- Never call blocking mobile Stop on Android's UI main thread.
- Use TDD: write the listed failing test, observe the expected failure, implement, rerun, then commit each task.
- Commit messages end with `Co-Authored-By: Kimi <noreply@moonshot.cn>`.

## File Structure

- `internal/lifecycle/actor.go`: actor context, completion, tracked workers and panic conversion.
- `internal/lifecycle/mailbox.go`: typed, never-closed command mailbox.
- `internal/lifecycle/children.go`: event-loop-confined child registry and joined close.
- `pkg/mode/pac.go`: context-aware, 30s-bounded PAC URL loading.
- `pkg/netstack/flow.go`: one client TCP/UDP flow actor and its relay workers.
- `pkg/netstack/supervisor.go`: dynamic flow registration, rejection during close and joined flow teardown.
- `pkg/netstack/forwarder.go`: context-aware dialers and synchronous endpoint creation wired to FlowSupervisor; joined UDP relay.
- `pkg/engine/runtime.go`: `Info`, `Runtime`, `NetworkGuard` contracts.
- `pkg/engine/transport.go`: attempt-local Prepare and idempotent SSH/yamux ownership.
- `pkg/engine/dataplane.go`: gVisor stack, TUN endpoint and FlowSupervisor ownership.
- `pkg/engine/engine.go`: root command loop and public lifecycle API.
- `pkg/engine/stack.go`: checked NIC setup and stack/link cleanup on construction errors.
- `pkg/client/network_guard.go`: idempotent CLI DNS restore guard with injectable test seams.
- `pkg/client/client.go`: thin CLI orchestration using Info and Runtime.
- `pkg/mobile/mobile.go`: narrow gomobile adapter with synchronous Stop and ordered events.
- `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`: blocking bridge calls confined off the main thread.
- `docs/en/Architecture.md`, `docs/zh/Architecture.md`: final lifecycle and package-boundary documentation.

---

### Task 1: Actor Runtime and Lifecycle Contracts

**Files:**
- Create: `internal/lifecycle/actor.go`
- Create: `internal/lifecycle/mailbox.go`
- Create: `internal/lifecycle/children.go`
- Create: `internal/lifecycle/actor_test.go`
- Create: `internal/lifecycle/children_test.go`
- Modify: `go.mod`, `go.sum`

**Interfaces:**
- Produces: `Start(parent, name, run) *Actor`, `(*Actor).Context() context.Context`, `Cancel()`, `Go(name, fn) bool`, `Done() <-chan struct{}`, `Wait() error`.
- Produces: `NewMailbox[T](capacity) *Mailbox[T]`, `Send(ctx, value) error`, `Receive() <-chan T`.
- Produces: event-loop-confined `Children.Add(Child) uint64`, `Remove(uint64)`, `CloseAll() error`.

- [ ] **Step 1: Add goleak and write failing actor tests**

Run `go get go.uber.org/goleak@v1.3.0`. Create `actor_test.go`:

```go
package lifecycle

import (
    "context"
    "errors"
    "strings"
    "sync"
    "testing"
    "time"

    "go.uber.org/goleak"
)

func TestActorCancelJoinsWorker(t *testing.T) {
    defer goleak.VerifyNone(t)
    workerStarted := make(chan struct{})
    workerExited := make(chan struct{})
    actor := Start(context.Background(), "test", func(ctx context.Context, a *Actor) error {
        if !a.Go("blocking", func(ctx context.Context) {
            close(workerStarted)
            <-ctx.Done()
            close(workerExited)
        }) {
            t.Error("worker was rejected before close")
        }
        <-ctx.Done()
        return nil
    })
    <-workerStarted
    actor.Cancel()
    if err := actor.Wait(); err != nil {
        t.Fatalf("Wait: %v", err)
    }
    select {
    case <-workerExited:
    default:
        t.Fatal("Wait returned before worker exited")
    }
}

func TestActorWorkerPanicBecomesTerminalError(t *testing.T) {
    defer goleak.VerifyNone(t)
    actor := Start(context.Background(), "test", func(ctx context.Context, a *Actor) error {
        a.Go("explode", func(context.Context) { panic("boom") })
        <-ctx.Done()
        return nil
    })
    err := actor.Wait()
    if err == nil || !strings.Contains(err.Error(), "explode") || !strings.Contains(err.Error(), "boom") {
        t.Fatalf("panic error = %v", err)
    }
}

func TestActorConcurrentWaitReturnsSameError(t *testing.T) {
    want := errors.New("terminal")
    actor := Start(context.Background(), "test", func(context.Context, *Actor) error { return want })
    results := make(chan error, 8)
    var callers sync.WaitGroup
    for range 8 {
        callers.Add(1)
        go func() {
            defer callers.Done()
            results <- actor.Wait()
        }()
    }
    callers.Wait()
    close(results)
    for got := range results {
        if !errors.Is(got, want) {
            t.Fatalf("Wait = %v, want %v", got, want)
        }
    }
}

func TestMailboxCancellation(t *testing.T) {
    mailbox := NewMailbox[int](0)
    ctx, cancel := context.WithCancel(context.Background())
    cancel()
    if err := mailbox.Send(ctx, 1); !errors.Is(err, context.Canceled) {
        t.Fatalf("Send = %v, want context.Canceled", err)
    }
}

func TestWaitHasDeadlineGuard(t *testing.T) {
    actor := Start(context.Background(), "test", func(ctx context.Context, a *Actor) error {
        <-ctx.Done()
        return nil
    })
    select {
    case <-actor.Done():
        t.Fatal("open actor completed unexpectedly")
    case <-time.After(20 * time.Millisecond):
    }
    actor.Cancel()
    if err := actor.Wait(); err != nil {
        t.Fatal(err)
    }
}
```

Create `children_test.go`:

```go
package lifecycle

import (
    "errors"
    "testing"
)

type testChild struct {
    calls  int
    result error
}

func (c *testChild) Close() error {
    c.calls++
    return c.result
}

func TestChildrenCloseAllAttemptsEveryChild(t *testing.T) {
    firstErr, secondErr := errors.New("first"), errors.New("second")
    first, second := &testChild{result: firstErr}, &testChild{result: secondErr}
    var children Children
    firstID := children.Add(first)
    secondID := children.Add(second)
    if firstID == secondID {
        t.Fatal("child IDs are not unique")
    }
    err := children.CloseAll()
    if !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
        t.Fatalf("CloseAll = %v, want both errors", err)
    }
    if first.calls != 1 || second.calls != 1 {
        t.Fatalf("Close calls = %d/%d, want 1/1", first.calls, second.calls)
    }
    if err := children.CloseAll(); err != nil {
        t.Fatalf("empty CloseAll = %v", err)
    }
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/lifecycle -count=1`
Expected: FAIL because `Start`, `Actor`, `Mailbox` and `Children` are undefined.

- [ ] **Step 3: Implement the actor runtime**

Create `actor.go`:

```go
package lifecycle

import (
    "context"
    "fmt"
    "runtime/debug"
    "sync"
)

type Actor struct {
    ctx    context.Context
    cancel context.CancelFunc
    done   chan struct{}

    workerMu     sync.Mutex
    workerClosed bool
    workers      sync.WaitGroup

    resultMu sync.RWMutex
    result   error
}

type PanicError struct {
    Worker string
    Value  any
    Stack  []byte
}

func (e *PanicError) Error() string {
    return fmt.Sprintf("%s panic: %v\n%s", e.Worker, e.Value, e.Stack)
}

func Start(parent context.Context, name string, run func(context.Context, *Actor) error) *Actor {
    ctx, cancel := context.WithCancel(parent)
    a := &Actor{ctx: ctx, cancel: cancel, done: make(chan struct{})}
    go func() {
        err := a.invoke(name, run)
        a.closeWorkers()
        a.resultMu.Lock()
        if err != nil && a.result == nil {
            a.result = err
        }
        a.resultMu.Unlock()
        close(a.done)
    }()
    return a
}

func (a *Actor) Context() context.Context { return a.ctx }
func (a *Actor) Done() <-chan struct{}     { return a.done }
func (a *Actor) Cancel()                   { a.cancel() }

func (a *Actor) Go(name string, fn func(context.Context)) bool {
    a.workerMu.Lock()
    if a.workerClosed {
        a.workerMu.Unlock()
        return false
    }
    a.workers.Add(1)
    a.workerMu.Unlock()
    go func() {
        defer a.workers.Done()
        defer func() {
            if value := recover(); value != nil {
                a.recordFatal(&PanicError{Worker: name, Value: value, Stack: debug.Stack()})
            }
        }()
        fn(a.ctx)
    }()
    return true
}

func (a *Actor) Wait() error {
    <-a.done
    a.resultMu.RLock()
    defer a.resultMu.RUnlock()
    return a.result
}

func (a *Actor) invoke(name string, run func(context.Context, *Actor) error) (err error) {
    defer func() {
        if value := recover(); value != nil {
            err = &PanicError{Worker: name, Value: value, Stack: debug.Stack()}
        }
    }()
    return run(a.ctx, a)
}

func (a *Actor) recordFatal(err error) {
    a.resultMu.Lock()
    if a.result == nil {
        a.result = err
    }
    a.resultMu.Unlock()
    a.cancel()
}

func (a *Actor) closeWorkers() {
    a.workerMu.Lock()
    a.workerClosed = true
    a.cancel()
    a.workerMu.Unlock()
    a.workers.Wait()
}
```

Create `mailbox.go`:

```go
package lifecycle

import "context"

type Mailbox[T any] struct{ ch chan T }

func NewMailbox[T any](capacity int) *Mailbox[T] {
    return &Mailbox[T]{ch: make(chan T, capacity)}
}
func (m *Mailbox[T]) Send(ctx context.Context, value T) error {
    select {
    case m.ch <- value:
        return nil
    case <-ctx.Done():
        return ctx.Err()
    }
}
func (m *Mailbox[T]) Receive() <-chan T { return m.ch }
```

Create `children.go`:

```go
package lifecycle

import "errors"

type Child interface {
    Close() error
}

// Children is confined to the owner actor's event loop.
type Children struct {
    next  uint64
    items map[uint64]Child
}

func (c *Children) Add(child Child) uint64 {
    c.next++
    if c.items == nil {
        c.items = make(map[uint64]Child)
    }
    c.items[c.next] = child
    return c.next
}

func (c *Children) Remove(id uint64) {
    delete(c.items, id)
}

func (c *Children) CloseAll() error {
    var result error
    for id, child := range c.items {
        result = errors.Join(result, child.Close())
        delete(c.items, id)
    }
    return result
}
```

- [ ] **Step 4: Run runtime tests and race detector**

Run: `go test -race ./internal/lifecycle -count=20`
Expected: PASS with no goleak or race reports.

- [ ] **Step 5: Commit**

```bash
git add internal/lifecycle go.mod go.sum
git commit -m "refactor: add supervised actor lifecycle primitives" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 2: Context-Aware PAC Loading and Dial Contracts

**Files:**
- Modify: `pkg/mode/pac.go`
- Modify: `pkg/mode/pac_test.go`
- Modify: `pkg/engine/router.go`
- Modify: `pkg/engine/protect.go`
- Modify: `pkg/netstack/forwarder.go`
- Modify: `pkg/engine/engine_test.go`
- Modify: `pkg/netstack/forwarder_test.go`
- Modify: `pkg/netstack/udp_idle_test.go`

**Interfaces:**
- Produces: `mode.Load(ctx context.Context, path string) (*PAC, error)`.
- Produces: `NewRouter(ctx context.Context, proxyMode, pac string) (netstack.Router, error)`.
- Produces: `Router.Route(ctx context.Context, target string) (bool, error)`.
- Produces: `DirectDialer func(ctx context.Context, network, addr string) (net.Conn, error)`; `TunnelDialer` remains unchanged.

- [ ] **Step 1: Write failing URL cancellation and timeout tests**

Add to `pac_test.go`:

```go
func TestLoadURLHonorsContext(t *testing.T) {
    started := make(chan struct{})
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        close(started)
        <-r.Context().Done()
    }))
    defer server.Close()
    ctx, cancel := context.WithCancel(context.Background())
    result := make(chan error, 1)
    go func() {
        _, err := Load(ctx, server.URL)
        result <- err
    }()
    <-started
    cancel()
    select {
    case err := <-result:
        if !errors.Is(err, context.Canceled) {
            t.Fatalf("Load = %v, want context.Canceled", err)
        }
    case <-time.After(time.Second):
        t.Fatal("Load did not stop after context cancellation")
    }
}

func TestLoadURLUsesThirtySecondClientTimeout(t *testing.T) {
    old := pacHTTPClient
    t.Cleanup(func() { pacHTTPClient = old })
    pacHTTPClient = &http.Client{Timeout: 20 * time.Millisecond}
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        <-r.Context().Done()
    }))
    defer server.Close()
    if _, err := Load(context.Background(), server.URL); err == nil {
        t.Fatal("expected HTTP client timeout")
    }
    if got := pacHTTPClient.Timeout; got != 20*time.Millisecond {
        t.Fatalf("test client timeout = %v", got)
    }
    if pacHTTPTimeout != 30*time.Second {
        t.Fatalf("production PAC timeout = %v, want 30s", pacHTTPTimeout)
    }
}
```

Update the four existing `Load` calls in `TestDecide`, `TestMultipleProxiesTakesFirst`, `TestConcurrentDecide` and `TestBuiltInPAC` to `Load(context.Background(), path)`; update `TestLoadMissingFileFails` the same way.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/mode -run 'TestLoadURL|TestDecide' -count=1`
Expected: FAIL to compile because `Load` still accepts one argument and `pacHTTPClient` is undefined.

- [ ] **Step 3: Implement bounded context-aware loading and dialers**

In `mode/pac.go`, replace `ParseUrl` with an explicit request, status check, bounded body read and `ParseBytes`:

```go
const pacHTTPTimeout = 30 * time.Second
var pacHTTPClient = &http.Client{Timeout: pacHTTPTimeout}

func Load(ctx context.Context, path string) (*PAC, error) {
    if path == "" {
        return loadString(builtinPAC)
    }
    p := &PAC{parser: new(gopac.Parser)}
    if u, err := url.Parse(path); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
        req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
        if err != nil {
            return nil, fmt.Errorf("parse PAC %s: %w", path, err)
        }
        resp, err := pacHTTPClient.Do(req)
        if err != nil {
            return nil, fmt.Errorf("parse PAC %s: %w", path, err)
        }
        defer resp.Body.Close()
        if resp.StatusCode != http.StatusOK {
            return nil, fmt.Errorf("parse PAC %s: HTTP %s", path, resp.Status)
        }
        body, err := io.ReadAll(resp.Body)
        if err != nil {
            return nil, fmt.Errorf("parse PAC %s: %w", path, err)
        }
        if err := p.parser.ParseBytes(body); err != nil {
            return nil, fmt.Errorf("parse PAC %s: %w", path, err)
        }
        return p, nil
    }
    if err := p.parser.Parse(path); err != nil {
        return nil, fmt.Errorf("parse PAC %s: %w", path, err)
    }
    return p, nil
}
```

Replace the router constructors/methods with:

```go
func NewRouter(ctx context.Context, proxyMode string, pac string) (netstack.Router, error) {
    switch proxyMode {
    case string(config.ProxyTypePAC):
        p, err := mode.Load(ctx, pac)
        if err != nil {
            return nil, fmt.Errorf("load PAC: %w", err)
        }
        return pacRouter{pac: p}, nil
    default:
        return globalRouter{}, nil
    }
}

func (globalRouter) Route(ctx context.Context, _ string) (bool, error) {
    if err := ctx.Err(); err != nil {
        return false, err
    }
    return false, nil
}

func (p pacRouter) Route(ctx context.Context, target string) (bool, error) {
    if err := ctx.Err(); err != nil {
        return false, err
    }
    host, _, err := net.SplitHostPort(target)
    if err != nil {
        host = target
    }
    direct, err := p.pac.Decide(host)
    if err != nil {
        log.Warnf("PAC decide for %s failed (%v), tunneling this flow", host, err)
        return false, nil
    }
    return direct, ctx.Err()
}
```

Keeping `Decide` serialized preserves gopac safety; the context is checked before and after evaluation.

Change `defaultDirectDial` to:

```go
func defaultDirectDial(ctx context.Context, network, addr string) (net.Conn, error) {
    d := net.Dialer{Timeout: dialTimeout}
    return d.DialContext(ctx, network, addr)
}
```

Change `protectedDirectDialer` to return `func(ctx context.Context, network, addr string) (net.Conn, error) { return d.DialContext(ctx, network, addr) }`. Update all test dialers and `staticRouter` to the exact new signatures; preserve native `*net.UDPConn` returns.

- [ ] **Step 4: Run affected tests**

Run: `go test -race ./pkg/mode ./pkg/netstack ./pkg/engine -count=1`
Expected: PASS; no `http.Get` or `ParseUrl` remains in `pkg/mode/pac.go`.

- [ ] **Step 5: Commit**

```bash
git add pkg/mode pkg/engine/router.go pkg/engine/protect.go pkg/engine/engine.go pkg/engine/engine_test.go pkg/netstack
git commit -m "refactor: make PAC loading and flow dialing cancellable" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 3: Join TUN Pump Goroutines

**Files:**
- Modify: `pkg/tun/tunendpoint.go`
- Modify: `pkg/tun/tunendpoint_test.go`

**Interfaces:**
- Preserves: `NewTunEndpoint(ctx, conn, mtu) (stack.LinkEndpoint, <-chan struct{})`.
- Strengthens: `Wait()` returns only after both pumps exit; `Close()` closes the channel endpoint and cancels pump contexts, while Engine later owns closing the TUN connection.
- Produces: `TerminalError() error` on the concrete endpoint, returning a worker panic after Wait; normal cancellation returns nil.

- [ ] **Step 1: Write failing Wait test**

```go
func TestTunEndpointWaitJoinsBothPumps(t *testing.T) {
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    conn := newErrConn()
    ep, _ := NewTunEndpoint(ctx, conn, 1500)
    ep.Attach(nil)
    waited := make(chan struct{})
    go func() {
        ep.Wait()
        close(waited)
    }()
    select {
    case <-waited:
        t.Fatal("Wait returned with both pumps blocked")
    case <-time.After(50 * time.Millisecond):
    }
    ep.Close()
    if err := conn.Close(); err != nil {
        t.Fatal(err)
    }
    select {
    case <-waited:
    case <-time.After(time.Second):
        t.Fatal("Wait did not join both pumps")
    }
}
```

Replace the goroutine-count assertion in `TestTunPumpsExitGracefullyOnConnClose` with a direct `ep.Wait()` after `ep.Close` and `conn.Close`.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./pkg/tun -run TestTunEndpointWaitJoinsBothPumps -count=1`
Expected: FAIL because `ep.Wait()` returns immediately.

- [ ] **Step 3: Supervise and join both pumps**

Add `attached atomic.Bool` and `actor *lifecycle.Actor` to `tunEndpoint`. Initialize the actor in `NewTunEndpoint` after setting `dead`:

```go
e.actor = lifecycle.Start(ctx, "tun-endpoint", func(ctx context.Context, _ *lifecycle.Actor) error {
    select {
    case <-ctx.Done():
        return nil
    case <-e.dead:
        return nil
    }
})
```

Move the two existing pump bodies into `writePump(ctx context.Context)` and `readPump(ctx context.Context)`; use the parameter instead of `e.ctx` for cancellation and error classification. Replace both raw goroutines in `Attach` with:

```go
e.once.Do(func() {
    e.attached.Store(true)
    if !e.actor.Go("tun-write", func(ctx context.Context) {
        defer e.markDead()
        e.writePump(ctx)
    }) {
        e.markDead()
    }
    if !e.actor.Go("tun-read", func(ctx context.Context) {
        defer e.markDead()
        e.readPump(ctx)
    }) {
        e.markDead()
    }
})
```

Implement Close, Wait and TerminalError:

```go
func (e *tunEndpoint) Close() {
    e.endpoint.Close()
    e.actor.Cancel()
}
func (e *tunEndpoint) Wait() {
    if e.attached.Load() {
        _ = e.actor.Wait()
    }
}
func (e *tunEndpoint) TerminalError() error {
    if !e.attached.Load() {
        return nil
    }
    return e.actor.Wait()
}
```

Do not close `e.tun` from `tunEndpoint.Close`; the Engine shutdown sequence owns that operation. Add `t.Cleanup` to every endpoint test that attaches pumps: call `ep.Close()`, close its test connection, then call `ep.Wait()`. Add a `panicConn` whose Read panics; declare `var panicErr *lifecycle.PanicError`, then assert dead closes, Wait joins, and `errors.As(ep.TerminalError(), &panicErr)` succeeds.

- [ ] **Step 4: Run TUN tests with race detection**

Run: `go test -race ./pkg/tun -count=10`
Expected: PASS with no blocked `Wait` or pump race.

- [ ] **Step 5: Commit**

```bash
git add pkg/tun/tunendpoint.go pkg/tun/tunendpoint_test.go
git commit -m "refactor: join TUN pump goroutines on shutdown" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 4: Supervised Client Flow Actors

**Files:**
- Create: `pkg/netstack/flow.go`
- Create: `pkg/netstack/flow_test.go`
- Modify: `pkg/netstack/forwarder.go`
- Modify: `pkg/netstack/handler.go`
- Modify: `pkg/netstack/handler_test.go`

**Interfaces:**
- Produces: `newFlowActor(parent, local, router, tunnel, direct, proto, id, onAnswer) *flowActor`.
- Produces: `(*flowActor).Close() error`, `Done() <-chan struct{}`, `Wait() error`.
- Consumes: Task 1 `lifecycle.Start` and Task 2 context-aware dial contracts.

- [ ] **Step 1: Write failing blocked-dial and panic tests**

Create a tracking `net.Conn` whose `Close` is idempotent and closes a `closed` channel. Add:

```go
func TestFlowCloseCancelsAndJoinsDial(t *testing.T) {
    local, peer := net.Pipe()
    defer peer.Close()
    dialStarted := make(chan struct{})
    dialExited := make(chan struct{})
    direct := DirectDialer(func(ctx context.Context, network, addr string) (net.Conn, error) {
        close(dialStarted)
        <-ctx.Done()
        close(dialExited)
        return nil, ctx.Err()
    })
    flow := newFlowActor(context.Background(), local, staticRouter{direct: true}, nil, direct, ProtoTCP, testEndpointID(), nil)
    <-dialStarted
    if err := flow.Close(); err != nil {
        t.Fatalf("Close = %v, want nil for administrative close", err)
    }
    select {
    case <-dialExited:
    default:
        t.Fatal("Close returned before dial worker exited")
    }
    if _, err := local.Write([]byte("x")); err == nil {
        t.Fatal("flow local connection was not closed")
    }
}

func TestFlowWorkerPanicIsReturned(t *testing.T) {
    local, peer := net.Pipe()
    defer peer.Close()
    router := routerFunc(func(context.Context, string) (bool, error) { panic("route boom") })
    flow := newFlowActor(context.Background(), local, router, nil, nil, ProtoTCP, testEndpointID(), nil)
    err := flow.Wait()
    if err == nil || !strings.Contains(err.Error(), "route boom") {
        t.Fatalf("Wait = %v, want panic", err)
    }
}
```

Define `routerFunc func(context.Context, string) (bool, error)` with a `Route` forwarding method in the test file.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/netstack -run 'TestFlowClose|TestFlowWorker' -count=1`
Expected: FAIL because `newFlowActor` is undefined.

- [ ] **Step 3: Implement the flow actor**

Create `flow.go` with these types and complete run/close methods:

```go
package netstack

import (
    "context"
    "fmt"
    "net"

    "gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
    "gvisor.dev/gvisor/pkg/tcpip/stack"

    "github.com/wencaiwulue/sship/internal/lifecycle"
)

type flowActor struct {
    actor    *lifecycle.Actor
    local    net.Conn
    router   Router
    tunnel   TunnelDialer
    direct   DirectDialer
    proto    byte
    id       stack.TransportEndpointID
    onAnswer func([]byte)
}

type dialResult struct {
    conn net.Conn
    err  error
}

func newFlowActor(parent context.Context, local net.Conn, router Router, tunnel TunnelDialer, direct DirectDialer, proto byte, id stack.TransportEndpointID, onAnswer func([]byte)) *flowActor {
    f := &flowActor{local: local, router: router, tunnel: tunnel, direct: direct, proto: proto, id: id, onAnswer: onAnswer}
    f.actor = lifecycle.Start(parent, "flow", f.run)
    return f
}

func (f *flowActor) run(ctx context.Context, actor *lifecycle.Actor) error {
    defer f.local.Close()
    network, err := networkForProto(f.proto)
    if err != nil {
        return err
    }
    dialed := make(chan dialResult)
    if !actor.Go("flow-dial", func(ctx context.Context) {
        conn, err := dialRemote(ctx, network, f.router, f.tunnel, f.direct, f.proto, f.id)
        if err != nil {
            select {
            case dialed <- dialResult{err: err}:
            case <-ctx.Done():
            }
            return
        }
        select {
        case dialed <- dialResult{conn: conn}:
        case <-ctx.Done():
            _ = conn.Close()
        }
    }) {
        return net.ErrClosed
    }

    var result dialResult
    select {
    case <-ctx.Done():
        return nil
    case result = <-dialed:
    }
    if result.err != nil {
        if ctx.Err() != nil {
            return nil
        }
        return result.err
    }
    if err := ctx.Err(); err != nil {
        _ = result.conn.Close()
        return nil
    }
    remote := result.conn
    defer remote.Close()

    relayed := make(chan struct{}, 1)
    if !actor.Go("flow-relay", func(context.Context) {
        defer func() { relayed <- struct{}{} }()
        switch f.proto {
        case ProtoTCP:
            pipe(f.local, remote)
        case ProtoUDP:
            local, ok := f.local.(*gonet.UDPConn)
            if !ok {
                return
            }
            serveUDPConn(local, remote, f.onAnswer)
        }
    }) {
        return net.ErrClosed
    }

    select {
    case <-ctx.Done():
        closeBoth(f.local, remote)
        <-relayed
        return nil
    case <-relayed:
        return nil
    }
}

func (f *flowActor) Close() error {
    f.actor.Cancel()
    return f.actor.Wait()
}
func (f *flowActor) Done() <-chan struct{} { return f.actor.Done() }
func (f *flowActor) Wait() error           { return f.actor.Wait() }

func networkForProto(proto byte) (string, error) {
    switch proto {
    case ProtoTCP:
        return "tcp", nil
    case ProtoUDP:
        return "udp", nil
    default:
        return "", fmt.Errorf("unknown protocol byte %#x", proto)
    }
}
```

The unbuffered dial handoff prevents a canceled actor from leaving a live connection in a buffered channel. Relay completion is deferred in its worker so a relay panic still wakes the actor; the lifecycle runtime retains the panic as the terminal error.

- [ ] **Step 4: Join UDP sibling workers**

Replace `serveUDPConn` with the same relay logic plus explicit join:

```go
func serveUDPConn(conn *gonet.UDPConn, remote net.Conn, onAnswer func([]byte)) {
    packetConn := isPacketConn(remote)
    remote = newIdleConn(remote)
    var workers sync.WaitGroup
    workers.Add(1)
    go func() {
        defer workers.Done()
        defer remote.Close()
        bufp := flowBufPool.Get().(*[]byte)
        defer flowBufPool.Put(bufp)
        buf := (*bufp)[:]
        for {
            n, err := conn.Read(buf)
            if err != nil {
                return
            }
            var writeErr error
            if packetConn {
                _, writeErr = remote.Write(buf[:n])
            } else {
                writeErr = WriteDatagram(remote, buf[:n])
            }
            if writeErr != nil {
                return
            }
        }
    }()
    defer func() {
        _ = conn.Close()
        _ = remote.Close()
        workers.Wait()
    }()

    var buf []byte
    if packetConn {
        bufp := flowBufPool.Get().(*[]byte)
        defer flowBufPool.Put(bufp)
        buf = (*bufp)[:]
    }
    for {
        var data []byte
        if packetConn {
            n, err := remote.Read(buf)
            if err != nil {
                return
            }
            data = buf[:n]
        } else {
            decoded, err := ReadDatagram(remote)
            if err != nil {
                return
            }
            data = decoded
        }
        if onAnswer != nil {
            onAnswer(data)
        }
        if _, err := conn.Write(data); err != nil {
            return
        }
    }
}
```

In `handleUDPStream`, add a `sync.WaitGroup`, call `Add(1)` before its stream→UDP goroutine, defer `Done` inside that goroutine, and replace the function's remote-close defer with:

```go
defer func() {
    _ = remote.Close()
    _ = stream.Close()
    workers.Wait()
}()
```

Retain the child's `defer remote.Close()` and both datagram loops unchanged; the outer defer now closes both ends and joins the child before returning.

- [ ] **Step 5: Run flow and regression tests**

Run: `go test -race ./pkg/netstack -count=10`
Expected: PASS, including all existing half-close and UDP idle tests.

- [ ] **Step 6: Commit**

```bash
git add pkg/netstack/flow.go pkg/netstack/flow_test.go pkg/netstack/forwarder.go pkg/netstack/handler_test.go
git commit -m "refactor: supervise client TCP and UDP flow lifecycles" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 5: FlowSupervisor and Forwarder Integration

**Files:**
- Create: `pkg/netstack/supervisor.go`
- Create: `pkg/netstack/supervisor_test.go`
- Modify: `pkg/netstack/forwarder.go`
- Modify: `pkg/netstack/forwarder_test.go`
- Modify: `pkg/netstack/udp_idle_test.go`

**Interfaces:**
- Produces: `NewFlowSupervisor(parent, router, tunnel, direct, onAnswer) *FlowSupervisor`.
- Produces: `(*FlowSupervisor).TCPForwarder(s *stack.Stack)` and `UDPForwarder(s *stack.Stack)` returning the same handler shapes as the current package functions.
- Produces: synchronous `(*FlowSupervisor).Close() error` and `Done() <-chan struct{}`.

- [ ] **Step 1: Write failing supervision tests**

Add both lifecycle tests:

```go
func TestFlowSupervisorCloseJoinsFlows(t *testing.T) {
    started := make(chan struct{})
    exited := make(chan struct{})
    direct := DirectDialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
        close(started)
        <-ctx.Done()
        close(exited)
        return nil, ctx.Err()
    })
    supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, direct, nil)
    local, peer := net.Pipe()
    defer peer.Close()
    if err := supervisor.start(local, ProtoTCP, testEndpointID()); err != nil {
        t.Fatal(err)
    }
    <-started
    if err := supervisor.Close(); err != nil {
        t.Fatalf("Close: %v", err)
    }
    select {
    case <-exited:
    default:
        t.Fatal("Close returned before the flow dialer exited")
    }
    if _, err := local.Write([]byte("x")); err == nil {
        t.Fatal("active flow local connection was not closed")
    }
}

func TestFlowSupervisorRejectsFlowAfterClose(t *testing.T) {
    supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, nil, nil)
    if err := supervisor.Close(); err != nil {
        t.Fatalf("Close: %v", err)
    }
    local, peer := net.Pipe()
    defer peer.Close()
    err := supervisor.start(local, ProtoTCP, testEndpointID())
    if !errors.Is(err, net.ErrClosed) {
        t.Fatalf("start after Close = %v, want net.ErrClosed", err)
    }
    if _, err := local.Write([]byte("x")); err == nil {
        t.Fatal("rejected local connection was not closed")
    }
}
```

Keep `TestUDPForwarderCreatesEndpointBeforeDialReturns` unchanged semantically: endpoint creation remains synchronous and only dialing/relay moves into a flow actor.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/netstack -run TestFlowSupervisor -count=1`
Expected: FAIL because `FlowSupervisor` and `start` are undefined.

- [ ] **Step 3: Implement the supervisor event loop**

Use these command types and a single owner event loop:

```go
type flowStartCommand struct {
    local    net.Conn
    proto    byte
    id       stack.TransportEndpointID
    accepted chan error
}
type flowDoneEvent struct {
    id uint64
}

type FlowSupervisor struct {
    actor    *lifecycle.Actor
    starts   *lifecycle.Mailbox[flowStartCommand]
    finished chan flowDoneEvent
    router   Router
    tunnel   TunnelDialer
    direct   DirectDialer
    onAnswer func([]byte)
}
```

Implement the constructor, event loop, start and close methods:

```go
func NewFlowSupervisor(parent context.Context, router Router, tunnel TunnelDialer, direct DirectDialer, onAnswer func([]byte)) *FlowSupervisor {
    s := &FlowSupervisor{
        starts: lifecycle.NewMailbox[flowStartCommand](1), finished: make(chan flowDoneEvent, 64),
        router: router, tunnel: tunnel, direct: direct, onAnswer: onAnswer,
    }
    s.actor = lifecycle.Start(parent, "flows", s.run)
    return s
}

func (s *FlowSupervisor) run(ctx context.Context, actor *lifecycle.Actor) error {
    var children lifecycle.Children
    for {
        select {
        case command := <-s.starts.Receive():
            if ctx.Err() != nil {
                command.accepted <- net.ErrClosed
                continue
            }
            flow := newFlowActor(ctx, command.local, s.router, s.tunnel, s.direct, command.proto, command.id, s.onAnswer)
            id := children.Add(flow)
            if !actor.Go("flow-watch", func(ctx context.Context) {
                <-flow.Done()
                select {
                case s.finished <- flowDoneEvent{id: id}:
                case <-ctx.Done():
                }
            }) {
                children.Remove(id)
                _ = flow.Close()
                command.accepted <- net.ErrClosed
                continue
            }
            command.accepted <- nil
        case event := <-s.finished:
            children.Remove(event.id)
        case <-ctx.Done():
            return children.CloseAll()
        }
    }
}

func (s *FlowSupervisor) start(local net.Conn, proto byte, id stack.TransportEndpointID) error {
    command := flowStartCommand{local: local, proto: proto, id: id, accepted: make(chan error, 1)}
    if err := s.starts.Send(s.actor.Context(), command); err != nil {
        _ = local.Close()
        return net.ErrClosed
    }
    select {
    case err := <-command.accepted:
        if err != nil {
            _ = local.Close()
        }
        return err
    case <-s.actor.Done():
        _ = local.Close()
        return net.ErrClosed
    }
}

func (s *FlowSupervisor) Close() error {
    s.actor.Cancel()
    return s.actor.Wait()
}
func (s *FlowSupervisor) Done() <-chan struct{} { return s.actor.Done() }
```

Replace the forwarder constructors with supervisor methods; neither method starts a naked goroutine:

```go
func (s *FlowSupervisor) TCPForwarder(st *stack.Stack) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
    return tcp.NewForwarder(st, 0, 100000, func(request *tcp.ForwarderRequest) {
        defer request.Complete(false)
        id := request.ID()
        w := &waiter.Queue{}
        endpoint, tcpErr := request.CreateEndpoint(w)
        if tcpErr != nil {
            log.Debugf("[TUN-TCP] create endpoint: %v", tcpErr)
            return
        }
        local := gonet.NewTCPConn(w, endpoint)
        if err := s.start(local, ProtoTCP, id); err != nil {
            log.Debugf("[TUN-TCP] start %s: %v", Target(id), err)
        }
    }).HandlePacket
}

func (s *FlowSupervisor) UDPForwarder(st *stack.Stack) func(stack.TransportEndpointID, *stack.PacketBuffer) bool {
    return udp.NewForwarder(st, func(request *udp.ForwarderRequest) bool {
        id := request.ID()
        w := &waiter.Queue{}
        endpoint, udpErr := request.CreateEndpoint(w)
        if udpErr != nil {
            log.Debugf("[TUN-UDP] create endpoint: %v", udpErr)
            return false
        }
        local := gonet.NewUDPConn(w, endpoint)
        if err := s.start(local, ProtoUDP, id); err != nil {
            log.Debugf("[TUN-UDP] start %s: %v", Target(id), err)
            return false
        }
        return true
    }).HandlePacket
}
```

Replace package-level forwarder construction in tests with a supervisor and close it in `t.Cleanup`.

- [ ] **Step 4: Run all forwarding tests**

Run: `go test -race ./pkg/netstack -count=10`
Expected: PASS; no forwarder uses `context.Background()` for flow creation.

- [ ] **Step 5: Commit**

```bash
git add pkg/netstack/supervisor.go pkg/netstack/supervisor_test.go pkg/netstack/forwarder.go pkg/netstack/forwarder_test.go pkg/netstack/udp_idle_test.go
git commit -m "refactor: supervise dynamic client flow registration" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 6: Runtime Types and CLI NetworkGuard

**Files:**
- Create: `pkg/engine/runtime.go`
- Create: `pkg/client/network_guard.go`
- Create: `pkg/client/network_guard_test.go`

**Interfaces:**
- Produces: `engine.Info{DNSServers []string, RemoteIPv6 bool}`.
- Produces: `engine.Runtime{TUN net.Conn, Network NetworkGuard, OnDNSAnswer func([]byte)}`.
- Produces: `engine.NetworkGuard` with `Restore() error`; nil Runtime.Network means no platform changes.
- Produces: `client.newDNSGuard(ctx, servers, device) (*dnsGuard, error)` and idempotent `Restore() error`.

- [ ] **Step 1: Write failing guard tests**

Inject `appendDNS` and `removeDNS` package variables. Test that `newDNSGuard` calls Append once, two Restore calls call Remove once, and both Restore calls return the identical sentinel error:

```go
func TestDNSGuardRestoreIsIdempotent(t *testing.T) {
    oldAppend, oldRemove := appendDNS, removeDNS
    t.Cleanup(func() { appendDNS, removeDNS = oldAppend, oldRemove })
    want := errors.New("restore failed")
    appends, removes := 0, 0
    appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
        appends++
        return nil
    }
    removeDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
        removes++
        return want
    }
    guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
    if err != nil {
        t.Fatal(err)
    }
    if !errors.Is(guard.Restore(), want) || !errors.Is(guard.Restore(), want) {
        t.Fatal("Restore did not preserve its stable error")
    }
    if appends != 1 || removes != 1 {
        t.Fatalf("Append/Remove calls = %d/%d, want 1/1", appends, removes)
    }
}
```

Also add the rollback-boundary test:

```go
func TestDNSGuardAppendFailureDoesNotRestore(t *testing.T) {
    oldAppend, oldRemove := appendDNS, removeDNS
    t.Cleanup(func() { appendDNS, removeDNS = oldAppend, oldRemove })
    want := errors.New("append failed")
    removes := 0
    appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { return want }
    removeDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
        removes++
        return nil
    }
    guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
    if guard != nil || !errors.Is(err, want) {
        t.Fatalf("newDNSGuard = %v, %v; want nil, append error", guard, err)
    }
    if removes != 0 {
        t.Fatalf("Remove called %d times after failed Append", removes)
    }
}
```

Exact snapshot restoration remains a later-spec non-goal.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/client -run TestDNSGuard -count=1`
Expected: FAIL because `newDNSGuard` and seams are undefined.

- [ ] **Step 3: Implement types and guard**

Create `runtime.go` with the exact public structs above. Implement the guard with `sync.Once` and a stored result:

```go
type dnsGuard struct {
    config dns.ClientConfig
    device *net.Interface
    once   sync.Once
    err    error
}

var (
    appendDNS = pkgdns.Append
    removeDNS = pkgdns.Remove
)

func newDNSGuard(ctx context.Context, servers []string, device *net.Interface) (*dnsGuard, error) {
    config := dns.ClientConfig{Servers: append([]string(nil), servers...)}
    if err := appendDNS(ctx, config, device); err != nil {
        return nil, err
    }
    return &dnsGuard{config: config, device: device}, nil
}

func (g *dnsGuard) Restore() error {
    g.once.Do(func() {
        g.err = removeDNS(context.Background(), g.config, g.device)
    })
    return g.err
}
```

Compile-time assert `var _ engine.NetworkGuard = (*dnsGuard)(nil)`.

- [ ] **Step 4: Run guard tests**

Run: `go test -race ./pkg/client ./pkg/engine -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add pkg/engine/runtime.go pkg/client/network_guard.go pkg/client/network_guard_test.go
git commit -m "refactor: add explicit runtime and network guard ownership" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 7: Attempt-Local Transport Preparation

**Files:**
- Create: `pkg/engine/transport.go`
- Modify: `pkg/engine/engine.go`
- Modify: `pkg/engine/engine_test.go`

**Interfaces:**
- Produces: `prepareTransport(ctx, cfg, protector) (preparedTransport, error)`.
- Produces: `preparedTransport{transport *transportActor, info Info, router netstack.Router, direct netstack.DirectDialer, mtu uint32}`.
- Produces: idempotent `(*transportActor).Close() error` joining yamux and SSH close errors.
- Preserves temporarily: existing public Engine API; Task 8 replaces it.

- [ ] **Step 1: Write failing transport cleanup tests**

Add these failing tests using the existing SSH fixtures:

```go
func TestPrepareTransportRemoteRunFailureClosesSSH(t *testing.T) {
    oldDial, oldRemoteRun := dialSSHRemote, remoteRun
    t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
    client, conn := newCloseTrackingSSHClient()
    dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
        return client, nil
    }
    remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
        return nil, nil, errors.New("remote command failed")
    }
    _, err := prepareTransport(context.Background(), Config{}, nil)
    if err == nil || !strings.Contains(err.Error(), "read remote resolv.conf") {
        t.Fatalf("prepareTransport error = %v", err)
    }
    select {
    case <-conn.closed:
    default:
        t.Fatal("acquired SSH client was not closed")
    }
}

func TestTransportCloseConcurrentCallers(t *testing.T) {
    client, conn := newCloseTrackingSSHClient()
    transport := &transportActor{sshClient: client}
    results := make(chan error, 8)
    for range 8 {
        go func() { results <- transport.Close() }()
    }
    for range 8 {
        if err := <-results; err != nil {
            t.Fatalf("Close: %v", err)
        }
    }
    select {
    case <-conn.closed:
    default:
        t.Fatal("SSH client was not closed")
    }
}
```

Extend `closeTrackingSSHConn` with an `atomic.Int32` close counter and assert it is one after the concurrent test. Add table cases for router failure and openTunnel failure by setting `cfg.Mode="pac"` with a missing PAC path and replacing `openTunnel` with an error return respectively; both use the same `newCloseTrackingSSHClient` assertion shown above.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/engine -run 'TestPrepareTransport|TestTransportClose' -count=1`
Expected: FAIL because `prepareTransport` and `transportActor` are undefined.

- [ ] **Step 3: Extract preparation with complete rollback**

Create `transport.go` with these owners and complete preparation function:

```go
package engine

import (
    "bytes"
    "context"
    "errors"
    "fmt"
    "sync"

    "github.com/hashicorp/yamux"
    "github.com/miekg/dns"
    gossh "golang.org/x/crypto/ssh"

    "github.com/wencaiwulue/sship/pkg/config"
    "github.com/wencaiwulue/sship/pkg/netstack"
    "github.com/wencaiwulue/sship/pkg/serverinstall"
    "github.com/wencaiwulue/sship/pkg/ssh"
)

type transportActor struct {
    sshClient *gossh.Client
    session   *yamux.Session
    once      sync.Once
    err       error
}

func (t *transportActor) Close() error {
    t.once.Do(func() {
        if t.session != nil {
            t.err = errors.Join(t.err, t.session.Close())
        }
        if t.sshClient != nil {
            t.err = errors.Join(t.err, t.sshClient.Close())
        }
    })
    return t.err
}

type preparedTransport struct {
    transport *transportActor
    info      Info
    router    netstack.Router
    direct    netstack.DirectDialer
    mtu       uint32
}

func prepareTransport(ctx context.Context, cfg Config, protector SocketProtector) (result preparedTransport, err error) {
    var client *gossh.Client
    var session *yamux.Session
    defer func() {
        if err == nil {
            return
        }
        if session != nil {
            err = errors.Join(err, session.Close())
        }
        if client != nil {
            err = errors.Join(err, client.Close())
        }
    }()

    if cfg.Mode != "" && cfg.Mode != string(config.ProxyTypeGlobal) && cfg.Mode != string(config.ProxyTypePAC) {
        return result, fmt.Errorf("invalid mode %q", cfg.Mode)
    }
    if cfg.MTU <= 0 {
        cfg.MTU = 1500
    }
    if cfg.Port <= 0 {
        cfg.Port = config.DefaultPort
    }
    sshCfg := cfg.SSH
    sshCfg.Dialer = NewProtectedDialer(protector)
    client, err = dialSSHRemote(ctx, &sshCfg, nil)
    if err != nil {
        return result, classifySshError(err)
    }
    stopCancel := context.AfterFunc(ctx, func() { _ = client.Close() })
    defer stopCancel()
    if cfg.InstallServer {
        if err = serverinstall.Ensure(ctx, client, cfg.Port, cfg.Version); err != nil {
            return result, fmt.Errorf("install server: %w", err)
        }
    }
    stdout, errout, err := remoteRun(ctx, client, "cat /etc/resolv.conf", nil)
    if err != nil {
        return result, fmt.Errorf("read remote resolv.conf: %w: %s", err, errout)
    }
    resolvConf, err := dns.ClientConfigFromReader(bytes.NewReader(stdout))
    if err != nil {
        return result, fmt.Errorf("parse remote resolv.conf: %w", err)
    }
    remoteV6 := probeV6(ctx, client)
    router, err := NewRouter(ctx, cfg.Mode, cfg.PAC)
    if err != nil {
        return result, err
    }
    session, err = openTunnel(client, fmt.Sprintf("127.0.0.1:%d", cfg.Port))
    if err != nil {
        return result, err
    }
    if err = ctx.Err(); err != nil {
        return result, err
    }
    result = preparedTransport{
        transport: &transportActor{sshClient: client, session: session},
        info: Info{DNSServers: append([]string(nil), resolvConf.Servers...), RemoteIPv6: remoteV6},
        router: router, direct: protectedDirectDialer(protector), mtu: uint32(cfg.MTU),
    }
    return result, nil
}
```

Refactor `Engine.Prepare` to call `prepareTransport` before taking `e.mu`. Change the test seam to `remoteRun func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error)`; its production body directly returns `ssh.RemoteRun(client, command, env)`, while cancellation is driven by the attempt's `AfterFunc` closing the client. Update all remoteRun fakes to accept and, when blocking, observe the new context.

On `ErrAlreadyPrepared` or generation mismatch, call `prepared.transport.Close()` and return the rejection error. On success assign `e.transport`, `e.session`, `e.sshClient`, `e.router`, `e.directDial`, `e.dnsServers` and `e.remoteIPv6` from the result. Add `transport *transportActor` to Engine and make the unstarted `Close` call `e.transport.Close()` once instead of independently closing session and SSH.

- [ ] **Step 4: Run Engine preparation tests**

Run: `go test -race ./pkg/engine -count=10`
Expected: PASS, including existing duplicate-Prepare and concurrent-close tests.

- [ ] **Step 5: Commit**

```bash
git add pkg/engine/transport.go pkg/engine/engine.go pkg/engine/engine_test.go
git commit -m "refactor: make transport preparation attempt-local" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 8: Root Engine Supervisor and Go Caller Migration

**Files:**
- Modify: `pkg/engine/engine.go`
- Create: `pkg/engine/dataplane.go`
- Modify: `pkg/engine/stack.go`
- Modify: `pkg/client/client.go`
- Modify: `pkg/mobile/mobile.go`
- Modify: `pkg/engine/engine_test.go`
- Modify: `pkg/engine/engine_e2e_test.go`
- Modify: `pkg/mobile/mobile_test.go`

**Interfaces:**
- Consumes: all prior task interfaces.
- Produces: final core API from Global Constraints; removes `Engine.Stop`, DNS getters and mutable `OnDNSAnswer`.
- Produces: `dataPlane.closeStack()`, `closeFlows() error`, `wait()`; Engine alone calls them in the prescribed order.

- [ ] **Step 1: Replace Engine tests with the new failing contract**

Add these failing contract tests and fixtures:

```go
func TestCloseDuringPrepareWaitsForWorker(t *testing.T) {
    client, conn := newCloseTrackingSSHClient()
    oldDial, oldRemoteRun := dialSSHRemote, remoteRun
    t.Cleanup(func() { dialSSHRemote, remoteRun = oldDial, oldRemoteRun })
    dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
        return client, nil
    }
    started := make(chan struct{})
    remoteRun = func(ctx context.Context, _ *gossh.Client, _ string, _ map[string]string) ([]byte, []byte, error) {
        close(started)
        <-ctx.Done()
        return nil, nil, ctx.Err()
    }
    e := New()
    prepared := make(chan error, 1)
    go func() {
        _, err := e.Prepare(context.Background(), Config{}, nil)
        prepared <- err
    }()
    <-started
    closed := make(chan error, 1)
    go func() { closed <- e.Close() }()
    select {
    case err := <-closed:
        if !errors.Is(err, context.Canceled) {
            t.Fatalf("Close = %v, want context.Canceled", err)
        }
    case <-time.After(time.Second):
        t.Fatal("Close did not cancel Prepare")
    }
    if err := <-prepared; !errors.Is(err, context.Canceled) {
        t.Fatalf("Prepare = %v, want context.Canceled", err)
    }
    select {
    case <-conn.closed:
    default:
        t.Fatal("Close returned before the attempt SSH client closed")
    }
}

func TestStartBeforePrepareConsumesRuntime(t *testing.T) {
    e := New()
    conn := newDeadConn()
    guard := &recordingGuard{}
    if err := e.Start(Runtime{TUN: conn, Network: guard}); err == nil {
        t.Fatal("Start before Prepare succeeded")
    }
    if !conn.isClosed() || guard.restores.Load() != 1 {
        t.Fatal("failed Start did not consume Runtime")
    }
    select {
    case <-e.Done():
    default:
        t.Fatal("failed Start did not reach terminal Done")
    }
}

func TestConcurrentCloseIsStable(t *testing.T) {
    e := New()
    results := make(chan error, 16)
    for range 16 {
        go func() { results <- e.Close() }()
    }
    for range 16 {
        if err := <-results; err != nil {
            t.Fatalf("Close new engine: %v", err)
        }
    }
    select {
    case <-e.Done():
    case <-time.After(time.Second):
        t.Fatal("Done did not close")
    }
}
```

Add these fixtures and assertions:

```go
type recordingGuard struct {
    restores atomic.Int32
    err      error
}

func (g *recordingGuard) Restore() error {
    g.restores.Add(1)
    return g.err
}

func (c *deadConn) isClosed() bool {
    c.mu.Lock()
    defer c.mu.Unlock()
    select {
    case <-c.closed:
        return true
    default:
        return false
    }
}
```

Add `TestEngineTunDeathPreservesCause`, `TestEngineExplicitCloseReturnsNil`, `TestEngineCloseJoinsRestoreFailure`, `TestRepeatedStartLeavesNewRuntimeWithCaller`, `TestDoneWaitsForBlockedFlow`, `TestCloseDuringStartWaitsForWorker` and `TestEnginePrepareWorkerPanic`. The restore-failure test uses `recordingGuard.err = errors.New("restore")` and requires `errors.Is(e.Wait(), guard.err)`. The repeated-Start test asserts the second connection and guard remain open so their caller can clean them. The blocked-flow test holds the dialer until context cancellation and asserts Done cannot fire before its `exited` channel closes.

For `TestCloseDuringStartWaitsForWorker`, replace `newStackRuntime` with a function that closes `startStarted`, waits for `ctx.Done`, closes `startExited` and returns a non-nil empty `stackRuntime` plus `ctx.Err()`. Drive Prepare with the existing successful fake SSH/DNS/yamux fixtures, call Start with `newDeadConn`, wait for `startStarted`, and assert Close returns only after `startExited` and the TUN close. For `TestEnginePrepareWorkerPanic`, make `dialSSHRemote` panic with `"prepare boom"`, declare `var panicErr *lifecycle.PanicError`, require `errors.As(e.Wait(), &panicErr)`, and require `strings.Contains(e.Wait().Error(), "prepare boom")`.

Remove retry-after-Close tests and replace them with `Prepare` returning `net.ErrClosed` on a terminal Engine.

- [ ] **Step 2: Run new tests to verify they fail**

Run: `go test ./pkg/engine -run 'TestCloseDuring|TestStartBefore|TestConcurrentClose' -count=1`
Expected: FAIL to compile against the old Prepare/Done/Close signatures.

- [ ] **Step 3: Implement DataPlane ownership and construction rollback**

Create `dataplane.go` with explicit partial-construction ownership:

```go
type stackRuntime struct {
    stack     *stack.Stack
    link      stack.LinkEndpoint
    linkDead  <-chan struct{}
    closeOnce sync.Once
}

func (r *stackRuntime) close() {
    r.closeOnce.Do(func() {
        if r.link != nil {
            r.link.Close()
        }
        if r.stack != nil {
            r.stack.Close()
        }
    })
}

func (r *stackRuntime) wait() {
    if r.stack != nil {
        r.stack.Wait()
    }
    if r.link != nil {
        r.link.Wait()
    }
}

type dataPlane struct {
    runtime *stackRuntime
    flows   *netstack.FlowSupervisor
}

func (d *dataPlane) closeStack() {
    if d != nil && d.runtime != nil {
        d.runtime.close()
    }
}
func (d *dataPlane) closeFlows() error {
    if d == nil || d.flows == nil {
        return nil
    }
    return d.flows.Close()
}
func (d *dataPlane) wait() {
    if d != nil && d.runtime != nil {
        d.runtime.wait()
    }
}
```

Change `newStack` to return `(*stackRuntime, error)` and allocate the result before `stack.New`. Add `var newStackRuntime = newStack` and make `newDataPlane` call that seam so tests can block or fail construction deterministically. Use a local failure helper:

```go
fail := func(err error) (*stackRuntime, error) {
    runtime.close()
    return runtime, err
}
```

Replace each option error with its existing message wrapped by `fail`, for example `return fail(fmt.Errorf("set ipv4 forwarding: %w", err))`. Check `CreateNICWithOptions` and use `return fail(fmt.Errorf("create NIC 1: %v", nicErr))`. Return the non-nil partial runtime together with the error; `close` is idempotent but `wait` is deliberately not called here. The Engine root receives the partial runtime, closes Runtime.TUN, and only then calls wait, avoiding a read-pump deadlock.

Construct FlowSupervisor only after newStack succeeds and register both protocol handlers:

```go
func newDataPlane(ctx context.Context, runtime Runtime, prepared preparedTransport) (*dataPlane, error) {
    plane := &dataPlane{}
    var err error
    plane.runtime, err = newStackRuntime(ctx, runtime.TUN, prepared.mtu)
    if err != nil {
        return plane, err
    }
    tunnel := TunnelDialer(func(ctx context.Context) (net.Conn, error) {
        if err := ctx.Err(); err != nil {
            return nil, err
        }
        return prepared.transport.session.Open()
    })
    plane.flows = netstack.NewFlowSupervisor(ctx, prepared.router, tunnel, prepared.direct, runtime.OnDNSAnswer)
    plane.runtime.stack.SetTransportProtocolHandler(tcp.ProtocolNumber, plane.flows.TCPForwarder(plane.runtime.stack))
    plane.runtime.stack.SetTransportProtocolHandler(udp.ProtocolNumber, plane.flows.UDPForwarder(plane.runtime.stack))
    return plane, nil
}
```

A Start worker that loses cancellation before handing off a fully constructed dataPlane calls `closeStack`, `closeFlows` and `wait` itself; the root has already closed Runtime.TUN on that path.

- [ ] **Step 4: Implement Engine commands and terminal result**

Use these commands and admission state; all response channels are buffered by one:

```go
type prepareCommand struct {
    ctx       context.Context
    cfg       Config
    protector SocketProtector
    result    chan prepareResult
}
type startCommand struct {
    runtime Runtime
    result  chan error
}
type prepareResult struct {
    info Info
    err  error
}
type prepareOutcome struct {
    command  prepareCommand
    prepared preparedTransport
    err      error
}
type startOutcome struct {
    command   startCommand
    dataPlane *dataPlane
    err       error
}

type engineState struct {
    phase     string
    prepared  preparedTransport
    runtime   Runtime
    dataPlane *dataPlane
}

type Engine struct {
    actor    *lifecycle.Actor
    prepares *lifecycle.Mailbox[prepareCommand]
    starts   *lifecycle.Mailbox[startCommand]
    startMu  sync.Mutex
    startUsed bool

    prepareMu   sync.Mutex
    prepareUsed bool
}

var ErrAlreadyStarted = errors.New("engine already started")

func New() *Engine {
    e := &Engine{
        prepares: lifecycle.NewMailbox[prepareCommand](1),
        starts: lifecycle.NewMailbox[startCommand](1),
    }
    e.actor = lifecycle.Start(context.Background(), "engine", e.run)
    return e
}

func (e *Engine) Prepare(ctx context.Context, cfg Config, protector SocketProtector) (Info, error) {
    e.prepareMu.Lock()
    if e.prepareUsed {
        e.prepareMu.Unlock()
        select {
        case <-e.actor.Done():
            return Info{}, net.ErrClosed
        default:
            return Info{}, ErrAlreadyPrepared
        }
    }
    e.prepareUsed = true
    e.prepareMu.Unlock()

    command := prepareCommand{ctx: ctx, cfg: cfg, protector: protector, result: make(chan prepareResult, 1)}
    sendCtx, cancel := context.WithCancel(ctx)
    stop := context.AfterFunc(e.actor.Context(), cancel)
    defer stop()
    defer cancel()
    if err := e.prepares.Send(sendCtx, command); err != nil {
        e.actor.Cancel()
        closeErr := e.actor.Wait()
        if ctx.Err() != nil {
            return Info{}, errors.Join(ctx.Err(), closeErr)
        }
        return Info{}, errors.Join(net.ErrClosed, closeErr)
    }
    select {
    case result := <-command.result:
        return result.info, result.err
    case <-e.actor.Done():
        select {
        case result := <-command.result:
            return result.info, result.err
        default:
            return Info{}, e.actor.Wait()
        }
    }
}

func (e *Engine) Start(runtime Runtime) error {
    e.startMu.Lock()
    if e.startUsed {
        e.startMu.Unlock()
        return ErrAlreadyStarted
    }
    e.startUsed = true
    e.startMu.Unlock()

    command := startCommand{runtime: runtime, result: make(chan error, 1)}
    if err := e.starts.Send(e.actor.Context(), command); err != nil {
        return errors.Join(net.ErrClosed, closeRuntime(runtime))
    }
    select {
    case err := <-command.result:
        return err
    case <-e.actor.Done():
        select {
        case err := <-command.result:
            return err
        default:
            return e.actor.Wait()
        }
    }
}

func (e *Engine) Close() error {
    e.actor.Cancel()
    return e.actor.Wait()
}
func (e *Engine) Wait() error             { return e.actor.Wait() }
func (e *Engine) Done() <-chan struct{}   { return e.actor.Done() }
```

Implement the event loop with unbuffered outcome channels and only event-loop-owned resource state:

```go
func (e *Engine) run(ctx context.Context, actor *lifecycle.Actor) error {
    state := engineState{phase: "New"}
    prepared := make(chan prepareOutcome)
    started := make(chan startOutcome)
    var tunnelDead, linkDead <-chan struct{}

    for {
        select {
        case <-ctx.Done():
            var cause error
            if state.phase == "Preparing" || state.phase == "Starting" {
                cause = ctx.Err()
            }
            return state.shutdown(cause)

        case command := <-e.prepares.Receive():
            if state.phase != "New" {
                command.result <- prepareResult{err: ErrAlreadyPrepared}
                continue
            }
            state.phase = "Preparing"
            actor.Go("prepare", func(workerCtx context.Context) {
                workerCtx, cancel := context.WithCancel(workerCtx)
                stop := context.AfterFunc(command.ctx, cancel)
                defer stop()
                defer cancel()
                result, err := prepareTransport(workerCtx, command.cfg, command.protector)
                select {
                case prepared <- prepareOutcome{command: command, prepared: result, err: err}:
                case <-workerCtx.Done():
                    if result.transport != nil {
                        _ = result.transport.Close()
                    }
                }
            })

        case outcome := <-prepared:
            if ctx.Err() != nil || outcome.command.ctx.Err() != nil {
                err := ctx.Err()
                if err == nil {
                    err = outcome.command.ctx.Err()
                }
                if outcome.prepared.transport != nil {
                    _ = outcome.prepared.transport.Close()
                }
                outcome.command.result <- prepareResult{err: err}
                return state.shutdown(err)
            }
            if outcome.err != nil {
                outcome.command.result <- prepareResult{err: outcome.err}
                return state.shutdown(outcome.err)
            }
            state.prepared = outcome.prepared
            state.phase = "Prepared"
            tunnelDead = state.prepared.transport.session.CloseChan()
            outcome.command.result <- prepareResult{info: outcome.prepared.info}

        case command := <-e.starts.Receive():
            state.runtime = command.runtime
            if state.phase != "Prepared" {
                err := errors.New("Prepare must succeed before Start")
                command.result <- err
                return state.shutdown(err)
            }
            if command.runtime.TUN == nil {
                err := errors.New("nil tun conn")
                command.result <- err
                return state.shutdown(err)
            }
            state.phase = "Starting"
            runtimeSnapshot := state.runtime
            transportSnapshot := state.prepared
            actor.Go("start", func(workerCtx context.Context) {
                plane, err := newDataPlane(workerCtx, runtimeSnapshot, transportSnapshot)
                select {
                case started <- startOutcome{command: command, dataPlane: plane, err: err}:
                case <-workerCtx.Done():
                    plane.closeStack()
                    _ = plane.closeFlows()
                    plane.wait()
                }
            })

        case outcome := <-started:
            state.dataPlane = outcome.dataPlane
            if ctx.Err() != nil {
                outcome.command.result <- ctx.Err()
                return state.shutdown(ctx.Err())
            }
            if outcome.err != nil {
                outcome.command.result <- outcome.err
                return state.shutdown(outcome.err)
            }
            state.phase = "Running"
            linkDead = state.dataPlane.runtime.linkDead
            outcome.command.result <- nil

        case <-tunnelDead:
            return state.shutdown(errors.New("tunnel closed"))
        case <-linkDead:
            result := state.shutdown(errors.New("link closed"))
            if endpoint, ok := state.dataPlane.runtime.link.(interface{ TerminalError() error }); ok {
                result = errors.Join(result, endpoint.TerminalError())
            }
            return result
        }
    }
}
```

`newDataPlane` returns its partially initialized `dataPlane` with construction errors so root shutdown retains ownership. `closeRuntime` restores NetworkGuard before closing TUN and joins both errors. Explicit Close in New/Prepared/Running has nil cause; cancellation during Prepare/Start preserves `context.Canceled`. The actor runtime joins operation workers after `run` returns and before closing Done.

- [ ] **Step 5: Implement the single shutdown sequence**

Use one event-loop-owned `shutdown` helper with this exact order:

```go
func (s *engineState) shutdown(cause error) error {
    var cleanup error
    if s.dataPlane != nil {
        s.dataPlane.closeStack()
    }
    if s.prepared.transport != nil {
        cleanup = errors.Join(cleanup, s.prepared.transport.Close())
    }
    if s.dataPlane != nil {
        cleanup = errors.Join(cleanup, s.dataPlane.closeFlows())
    }
    cleanup = errors.Join(cleanup, closeRuntime(s.runtime))
    if s.dataPlane != nil {
        s.dataPlane.wait()
    }
    return errors.Join(cause, cleanup)
}

func closeRuntime(runtime Runtime) error {
    var cleanup error
    if runtime.Network != nil {
        cleanup = errors.Join(cleanup, runtime.Network.Restore())
    }
    if runtime.TUN != nil {
        cleanup = errors.Join(cleanup, runtime.TUN.Close())
    }
    return cleanup
}
```

The actor context has already been canceled when shutdown runs. After shutdown returns, the lifecycle runtime closes worker admission and joins Prepare/Start workers before closing Done. Attempt-local workers close uncommitted resources on cancellation, so no callback can publish new resources afterward.

- [ ] **Step 6: Migrate CLI to the final API**

Replace `Connect` with the following ownership structure and change `buildTunConf` to accept `servers []string` instead of rebuilding a DNS config from Engine getters:

```go
func Connect(ctx context.Context, cfg *config.ClientConfig) (result error) {
    e := engine.New()
    engineConfig := engine.Config{
        SSH: cfg.SSH, Mode: cfg.Mode, PAC: cfg.PAC, Port: cfg.Port,
        MTU: config.DefaultMTU, InstallServer: cfg.InstallServer, Version: cfg.Version,
    }
    info, err := e.Prepare(ctx, engineConfig, nil)
    if err != nil {
        return err
    }

    var runtime engine.Runtime
    startCalled := false
    defer func() {
        if startCalled {
            return
        }
        result = errors.Join(result, e.Close())
        if runtime.Network != nil {
            result = errors.Join(result, runtime.Network.Restore())
        }
        if runtime.TUN != nil {
            result = errors.Join(result, runtime.TUN.Close())
        }
    }()

    if !info.RemoteIPv6 {
        switch cfg.Stack {
        case string(config.DualStack):
            log.Warnf("server has no IPv6 connectivity; using IPv4 only")
            cfg.Stack = string(config.SingleStackIPv4)
        case string(config.SingleStackIPv6):
            return fmt.Errorf("server has no IPv6 connectivity; ipv6-only mode cannot work")
        }
    }
    tunConf, err := buildTunConf(cfg, info.DNSServers)
    if err != nil {
        return err
    }
    listener, err := tun.Listener(tunConf)
    if err != nil {
        return err
    }
    defer func() { _ = listener.Close() }()
    tunConn, err := listener.Accept()
    if err != nil {
        return err
    }
    _ = listener.Close()
    runtime.TUN = tunConn

    device, err := util.GetTunDevice(listener.Addr().(*net.IPAddr).IP)
    if err != nil {
        return err
    }
    guard, err := newDNSGuard(ctx, info.DNSServers, device)
    if err != nil {
        return err
    }
    runtime.Network = guard
    runtime.OnDNSAnswer = newDNSAnswerRouter(device.Name)

    startCalled = true
    if err := e.Start(runtime); err != nil {
        return err
    }
    log.Infof("sship is up, press ctrl-c to stop")
    select {
    case <-ctx.Done():
        return errors.Join(ctx.Err(), e.Close())
    case <-e.Done():
        return e.Wait()
    }
}
```

Delete `dnsConfigFromEngine` and the old Stop call. In `buildTunConf`, iterate directly over `servers`; retain the existing CIDR validation, address selection and route construction unchanged. The deferred pre-Start cleanup runs only while the caller owns Runtime; the first Start sets `startCalled` before ownership transfers and Engine handles every subsequent path.

- [ ] **Step 7: Migrate gomobile and Go tests**

Change `coreEngine` to the final core signatures. Mobile Prepare uses the returned Info and stores `remoteIPv6` under `fingerprintMu`; `RemoteIPv6()` acquires `fingerprintMu.RLock` and reads that snapshot. Mobile Start calls:

```go
if err := e.eng.Start(core.Runtime{TUN: conn}); err != nil {
    return err
}
```

Do not close `conn` after the first core Start call; core owns it on failure and success. Keep construction failure ownership in `newFileConn`. Serialize listener events through one mobile actor: publish OnConnected after successful Start, then wait for core Done and publish OnDisconnected. The terminal reason is `"stopped"` when `Wait()` is nil, otherwise `Wait().Error()`.

Implement the mobile event actor and synchronous Stop:

```go
type Engine struct {
    eng    coreEngine
    config engine.Config

    fingerprintMu      sync.RWMutex
    hostKeyFingerprint string
    remoteIPv6         bool

    ctx    context.Context
    cancel context.CancelFunc

    eventsMu sync.Mutex
    events   *lifecycle.Actor
}

func (e *Engine) startEvents(listener EventListener) {
    e.eventsMu.Lock()
    defer e.eventsMu.Unlock()
    e.events = lifecycle.Start(context.Background(), "mobile-events", func(context.Context, *lifecycle.Actor) error {
        if listener != nil {
            listener.OnConnected()
        }
        <-e.eng.Done()
        if listener != nil {
            reason := "stopped"
            if err := e.eng.Wait(); err != nil {
                reason = err.Error()
            }
            listener.OnDisconnected(reason)
        }
        return nil
    })
}

func (e *Engine) Stop() error {
    e.cancel()
    result := e.eng.Close()
    e.eventsMu.Lock()
    events := e.events
    e.eventsMu.Unlock()
    if events != nil {
        result = errors.Join(result, events.Wait())
    }
    return result
}
```

Call `e.startEvents(l)` immediately after successful core Start; do not start a second watcher and do not close conn in the event actor. Update mobile fakes to return Info, accept Runtime, expose `<-chan struct{}`, provide Wait and return error from Close; delete fake Stop methods. Update e2e calls to `info, err := Prepare`, `Start(Runtime{TUN: conn})`, and `Close` instead of Stop.

- [ ] **Step 8: Run all Go tests and race detection**

Run: `gofmt -w internal/lifecycle pkg/engine pkg/client pkg/mobile pkg/netstack pkg/tun`
Run: `go test -race ./... -count=1`
Expected: PASS with no old `Engine.Stop`, `DnsServers()` core getter or `<-chan error` Done references.

- [ ] **Step 9: Commit**

```bash
git add pkg/engine pkg/client pkg/mobile
git commit -m "refactor: make Engine the synchronous session supervisor" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 9: Android Blocking-Call Confinement

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`
- Modify: `pkg/mobile/mobile_test.go`

**Interfaces:**
- Consumes: mobile `Stop() error` and ordered events from Task 8.
- Preserves: current Android reconnect policy and full state-machine redesign remains out of scope.

- [ ] **Step 1: Write failing mobile event-order and Stop tests**

Add a recording listener and the following tests against the controllable fake core:

```go
type recordingListener struct {
    mu           sync.Mutex
    events       []string
    disconnected chan struct{}
}

func (l *recordingListener) OnConnected() {
    l.mu.Lock()
    l.events = append(l.events, "connected")
    l.mu.Unlock()
}
func (l *recordingListener) OnDisconnected(string) {
    l.mu.Lock()
    l.events = append(l.events, "disconnected")
    l.mu.Unlock()
    close(l.disconnected)
}
func (l *recordingListener) snapshot() []string {
    l.mu.Lock()
    defer l.mu.Unlock()
    return append([]string(nil), l.events...)
}

func TestEngineEventsAreOrderedAndTerminal(t *testing.T) {
    oldNewFileConn := newFileConn
    t.Cleanup(func() { newFileConn = oldNewFileConn })
    left, right := net.Pipe()
    t.Cleanup(func() { _ = right.Close() })
    newFileConn = func(int, int) (net.Conn, error) { return left, nil }
    coreEngine := &fakeCoreEngine{done: make(chan struct{})}
    e := NewEngine()
    e.eng = coreEngine
    listener := &recordingListener{disconnected: make(chan struct{})}
    if err := e.Start(7, 1500, listener); err != nil {
        t.Fatal(err)
    }
    if got := listener.snapshot(); len(got) != 1 || got[0] != "connected" {
        t.Fatalf("events before Done = %v", got)
    }
    close(coreEngine.done)
    select {
    case <-listener.disconnected:
    case <-time.After(time.Second):
        t.Fatal("OnDisconnected did not follow Done")
    }
    got := listener.snapshot()
    if len(got) != 2 || got[0] != "connected" || got[1] != "disconnected" {
        t.Fatalf("event order = %v", got)
    }
}

func TestEngineStopWaitsForCoreClose(t *testing.T) {
    coreEngine := &fakeCoreEngine{done: make(chan struct{})}
    e := NewEngine()
    e.eng = coreEngine
    coreEngine.closeStarted = make(chan struct{})
    coreEngine.closeRelease = make(chan struct{})
    stopped := make(chan error, 1)
    go func() { stopped <- e.Stop() }()
    <-coreEngine.closeStarted
    select {
    case <-stopped:
        t.Fatal("Stop returned before core Close")
    case <-time.After(30 * time.Millisecond):
    }
    close(coreEngine.closeRelease)
    if err := <-stopped; err != nil {
        t.Fatalf("Stop: %v", err)
    }
}
```

Extend `fakeCoreEngine.Close` to close `closeStarted` when non-nil, wait for `closeRelease` when non-nil, then perform its one idempotent close and close `done`. Change `closeCalls` to `atomic.Int32` and update existing assertions to `closeCalls.Load()`.

Add the concurrent wrapper test:

```go
func TestEngineStopConcurrent(t *testing.T) {
    coreEngine := &fakeCoreEngine{done: make(chan struct{})}
    e := NewEngine()
    e.eng = coreEngine
    results := make(chan error, 2)
    go func() { results <- e.Stop() }()
    go func() { results <- e.Stop() }()
    for range 2 {
        if err := <-results; err != nil {
            t.Fatalf("Stop: %v", err)
        }
    }
    if got := coreEngine.closeCalls.Load(); got != 1 {
        t.Fatalf("core Close calls = %d, want 1", got)
    }
}
```

The event-order test must not call Close a second time after closing done; `TestStopBeforeStart` covers repeated Stop separately.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./pkg/mobile -run 'TestEngineEvents|TestEngineStop' -count=1`
Expected: FAIL if terminal callbacks race OnConnected or Stop returns before core Close.

- [ ] **Step 3: Confine every blocking Android bridge call**

`SshipVpnService.scope` already uses `Dispatchers.Default.limitedParallelism(1)`, so `teardown`, `cleanupFailedCycle`, `disconnect`, `replaceConnectCycle` and `onDestroy` must not invoke blocking Stop directly on that confined dispatcher. Add a suspend helper:

```kotlin
private suspend fun stopEngine(target: Engine?) {
    if (target == null) return
    withContext(Dispatchers.IO) {
        runCatching { target.stop() }
            .onFailure { Mobile.addLog("app: stop failed: ${it.message}") }
    }
}
```

Make `teardown` and `cleanupFailedCycle` suspend. Capture and clear `engine` on the confined dispatcher before awaiting IO so no new command can accidentally stop a replacement:

```kotlin
private suspend fun teardown() {
    val old = engine
    engine = null
    stopEngine(old)
}
```

Use this exact replacement ordering so a superseding command cannot start its replacement before the old close finishes:

```kotlin
private suspend fun replaceConnectCycle(p: Profile) {
    connectJob?.cancel()
    val generation = ++connectGeneration
    teardown()
    if (generation != connectGeneration) return
    profile = p
    connectJob = scope.launch { connectWithRetry(p, generation, resumed = false) }
}

private suspend fun cleanupFailedCycle(eng: Engine, fd: ParcelFileDescriptor?) {
    if (engine === eng) engine = null
    stopEngine(eng)
    runCatching { fd?.close() }
}
```

Make `failConnect`, `disconnect`, `handleDisconnect` and `cleanupFailedCycle` callers use these suspend functions from their existing coroutines. In the `builder.establish()` null branch, clear the published engine if it is still `eng`, call `stopEngine(eng)`, and return `VpnPermissionDeniedException`. Preserve `onDestroy` behavior: schedule final cleanup before canceling scope. Do not call `runBlocking` on the main thread and do not change retry counts/backoff.

- [ ] **Step 4: Run mobile and Android checks**

Run: `go test -race ./pkg/mobile -count=10`
Run: `cd android && ./gradlew testDebugUnitTest assembleDebug assembleRelease lint`
Expected: PASS. If the Gradle wrapper is absent, use the repository-documented `gradle` command and record that substitution.

- [ ] **Step 5: Commit**

```bash
git add pkg/mobile/mobile_test.go android/app/src/main/java/dev/sship/app/SshipVpnService.kt
git commit -m "refactor: confine synchronous VPN shutdown off Android UI" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 10: Leak Gates, Documentation and End-to-End Verification

**Files:**
- Modify: `internal/lifecycle/actor_test.go`
- Modify: `pkg/netstack/flow_test.go`
- Modify: `pkg/netstack/supervisor_test.go`
- Modify: `pkg/engine/engine_test.go`
- Modify: `docs/en/Architecture.md`
- Modify: `docs/zh/Architecture.md`

**Interfaces:**
- Verifies every public interface and invariant from the spec; produces no new production API.

- [ ] **Step 1: Add final leak assertions**

Add `defer goleak.VerifyNone(t)` to the focused actor, flow, supervisor and Engine lifecycle tests. If a third-party goroutine is still initializing during a test, use a documented exact-prefix/stack match for that third-party frame and prove the project actor is Done first; do not suppress `github.com/wencaiwulue/sship` frames.

Run the focused tests with count 50:

```bash
go test -race ./internal/lifecycle ./pkg/netstack ./pkg/engine ./pkg/mobile -run 'TestActor|TestFlow|TestClose|TestStart|TestEngine|TestTun' -count=50
```

Expected: PASS without goroutine growth or flaky early Done.

- [ ] **Step 2: Update architecture documentation**

In both architecture docs, add `internal/lifecycle` to the package tree and replace the failure-only cleanup description with:

```text
Prepare/Start workers are supervised by one Engine actor. Close stops new
flows, cancels dials, closes stack and transport, joins flows, restores the
NetworkGuard, closes TUN, then joins TUN/stack workers. Done and Connect return
only after that sequence finishes. Normal TCP half-close is unchanged.
```

Use equivalent Chinese wording in the Chinese document. Do not claim server active-session teardown, exact DNS snapshots or the Android full state machine are complete.

- [ ] **Step 3: Run complete unit and static checks**

```bash
gofmt -w internal/lifecycle pkg/engine pkg/client pkg/mobile pkg/netstack pkg/tun
go test -race ./... -count=1
go vet ./...
git diff --check
```

Expected: all commands PASS and `git diff --check` prints nothing.

- [ ] **Step 4: Run real data-plane e2e**

Run: `make test-e2e`
Expected: docker compose sshd/httpbin tests and `pkg/engine` e2e tests PASS, including explicit Close, unexpected link death and duplicate Prepare behavior. If Docker is unavailable, record the exact prerequisite failure; do not mark this step passed.

- [ ] **Step 5: Run Android build gate**

Run: `make android`
Expected: gomobile binding, debug/release APK builds PASS. If SDK/NDK/signing prerequisites are absent, record the exact failure and run CI's available unsigned build checks; an unsigned release artifact is not installable.

- [ ] **Step 6: Commit verification and documentation**

```bash
git add internal/lifecycle pkg/netstack pkg/engine docs/en/Architecture.md docs/zh/Architecture.md
git commit -m "test: verify supervised client resource teardown" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

If no test or documentation file changed during verification, skip this commit rather than creating an empty commit.
