# Agent Contribution Guide

These rules apply to every contribution and pull request. The lifecycle rules are mandatory whenever code creates, owns, transfers, or releases connections, file descriptors, goroutines, sessions, listeners, routes, DNS changes, or other resources.

## Resource lifecycle contract

### Ownership and transfer

- Give every resource exactly one owner at each point in its lifetime.
- Make acquisition and ownership transfer explicit in the API and comments. State whether a failed call consumes its arguments.
- On every construction or startup failure, release everything acquired by that attempt before returning. Do not rely on process exit, GC, or finalizers for normal cleanup.
- Keep pre-transfer cleanup with the caller and post-transfer cleanup with the new owner. Never leave both sides responsible for the same close.
- A detached or transferred OS descriptor must have exactly one close owner.

### Supervision and goroutines

- Use a supervisor for components with dynamic children or long-running work. Keep lifecycle state transitions in the owning actor's event loop.
- Register every owned goroutine with its supervisor, or with an existing low-level owner that demonstrably joins it. Do not start untracked background work.
- Do not close actor command channels. Completion channels and cancellation signals must not permit `send on closed channel` races.
- Never wait synchronously for the actor or callback that is currently executing. Check reentrant callbacks for lock and self-join deadlocks.
- Close-driven cancellation must unblock every owned Read, Write, Accept, dial, Open, HTTP request, timer, and wait. Use contexts where supported and close the underlying resource where necessary.

### Close and completion

- Public `Close`/`Stop` operations are synchronous, idempotent, and safe for concurrent callers.
- Before `Close` returns, the owner must stop accepting new work, close owned resources, terminate child actors, and join owned goroutines.
- `Done` must close only after that teardown is complete. It must not mean merely that cancellation was requested or the primary connection closed.
- Preserve the original terminal cause. Attempt all cleanup steps after an error and aggregate cleanup failures with `errors.Join`.
- Administrative close is not an unexpected link/tunnel failure. If cancellation races with child-death notification, administrative cancellation wins.
- A context used by a persistent resource belongs to that resource's session, not to the worker that created it. Never cancel a transport-owning context merely because a Prepare/Start worker returned.
- Normal protocol semantics such as TCP half-close and delayed response draining remain intact. Administrative close may forcibly terminate active flows.
- Callbacks that report disconnection run only after core teardown. Connected precedes disconnected. Public callback APIs must tolerate synchronous lifecycle calls from callbacks.

## Change discipline

- Use TDD for behavior changes: add a failing regression, observe the expected failure, implement the minimal fix, then verify it passes.
- Cover startup failure, partial construction, cancellation during setup, normal close, child failure, panic after acquisition, repeated close, and concurrent close when relevant.
- Test actual resource release and goroutine exit, not only state flags or mock calls.
- Keep changes scoped. Do not refactor unrelated legacy code while implementing a feature or fixing a bug.
- Update comments and architecture documents when lifecycle ownership or completion semantics change.

## Verification and pull requests

For every PR, include the commands actually run and their results. Do not describe an unexecuted or unavailable gate as passing.

For Go lifecycle or concurrency changes, run unless the PR explicitly documents why they are not applicable:

```bash
go test -race ./... -count=1
go vet ./...
```

For focused lifecycle work, also run the relevant repeated race/leak tests. Never hide project goroutines with broad goleak filters; fix fixture and production cleanup instead.

Run the applicable integration gates:

```bash
make test-e2e   # Docker-backed SSH/yamux data plane
make smoke-linux  # Real Linux TUN and traffic path; needs Docker/TUN support
make android    # Android binding and APK builds; needs SDK/NDK/Java/Gradle
```

If Docker, Android, a physical device, or another prerequisite is unavailable, record the exact unverified gate and reason in the PR. Review the diff for resource lifecycle regressions before requesting merge.

## References

- Client lifecycle design: `docs/superpowers/specs/2026-12-05-client-lifecycle-supervisor-design.md`
- Client lifecycle implementation plan: `docs/superpowers/plans/2026-12-05-client-lifecycle-supervisor.md`
