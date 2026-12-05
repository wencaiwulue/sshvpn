// Package engine is the sship data-plane core: SSH dial, remote resolv.conf
// discovery, yamux tunnel, gVisor stack + forwarders. It is agnostic to where
// the TUN endpoint comes from and to how DNS is configured.
package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/ssh"
)

// Config is the engine-level config: everything the data plane needs,
// nothing platform-specific (no TUN creation, no local DNS setup).
type Config struct {
	SSH  ssh.SshConfig
	Mode string // "global" | "pac" ("" means "global")
	PAC  string // PAC path or URL when Mode == "pac"
	Port int    // server loopback port (<= 0 → config.DefaultPort)
	MTU  int    // gVisor link MTU (0 → 1500); the CLI passes config.DefaultMTU
	// InstallServer bootstraps the sship server on the remote host over SSH
	// when nothing is listening on the loopback port (--install-server).
	InstallServer bool
	// Version is the client version used to pick the matching server release
	// ("latest" resolves to the newest tag). Only used with InstallServer.
	Version string
}

// ErrAlreadyPrepared reports a rejected Prepare on an engine whose one
// preparation attempt is still active or has succeeded.
var ErrAlreadyPrepared = errors.New("engine already prepared")

// ErrAlreadyStarted reports a repeated Start. The repeated call does not
// consume its Runtime; the caller retains ownership of that Runtime.
var ErrAlreadyStarted = errors.New("engine already started")

// Package-level seams let white-box tests control network progress without
// changing the public configuration API or requiring a test SSH server.
var (
	dialSSHRemote = ssh.DialSshRemote
	remoteRun     = func(_ context.Context, client *gossh.Client, command string, env map[string]string) ([]byte, []byte, error) {
		return ssh.RemoteRun(client, command, env)
	}
	openTunnel = netstack.DialTunnel
	// probeV6 is a test seam for the IPv6 connectivity probe.
	probeV6 = probeRemoteIPv6
)

type prepareCommand struct {
	ctx       context.Context
	cfg       Config
	protector SocketProtector
	result    chan prepareResult
}

type startCommand struct {
	runtime  Runtime
	result   chan error
	accepted chan struct{}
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

// Engine is the root supervisor for one terminal VPN session. The first Start
// consumes its Runtime on every path; a repeated Start leaves the new Runtime
// with its caller. Done closes only after all owned resources and workers stop.
type Engine struct {
	actor     *lifecycle.Actor
	prepares  *lifecycle.Mailbox[prepareCommand]
	starts    *lifecycle.Mailbox[startCommand]
	startMu   sync.Mutex
	startUsed bool

	prepareMu   sync.Mutex
	prepareUsed bool
}

// New returns an engine with a live, non-nil Done channel.
func New() *Engine {
	e := &Engine{
		prepares: lifecycle.NewMailbox[prepareCommand](1),
		starts:   lifecycle.NewMailbox[startCommand](1),
	}
	e.actor = lifecycle.Start(context.Background(), "engine", e.run)
	return e
}

// Prepare establishes the SSH connection, remote DNS information, router and
// yamux tunnel. An Engine admits only one Prepare attempt and is terminal after
// Prepare fails, is canceled, or is closed.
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
			err := e.actor.Wait()
			if err == nil {
				err = net.ErrClosed
			}
			return Info{}, err
		}
	}
}

// Start constructs the data plane and transfers ownership of runtime to the
// Engine, including when Start fails or is canceled.
func (e *Engine) Start(runtime Runtime) error {
	e.startMu.Lock()
	if e.startUsed {
		e.startMu.Unlock()
		return ErrAlreadyStarted
	}
	e.startUsed = true
	e.startMu.Unlock()

	command := startCommand{runtime: runtime, result: make(chan error, 1), accepted: make(chan struct{})}
	if err := e.starts.Send(e.actor.Context(), command); err != nil {
		return errors.Join(net.ErrClosed, closeRuntime(runtime))
	}
	select {
	case err := <-command.result:
		if err != nil {
			<-e.actor.Done()
		}
		return err
	case <-e.actor.Done():
		select {
		case err := <-command.result:
			if err != nil {
				<-e.actor.Done()
			}
			return err
		default:
			err := e.actor.Wait()
			select {
			case <-command.accepted:
				return err
			default:
				return errors.Join(net.ErrClosed, err, closeRuntime(runtime))
			}
		}
	}
}

// Close synchronously stops the engine and joins all owned workers.
func (e *Engine) Close() error {
	e.actor.Cancel()
	return e.actor.Wait()
}

// Wait returns the stable terminal result after Done closes.
func (e *Engine) Wait() error { return e.actor.Wait() }

// Done closes after teardown and worker joining complete.
func (e *Engine) Done() <-chan struct{} { return e.actor.Done() }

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
			close(command.accepted)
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

// shutdown is confined to the Engine event loop. TUN is closed before waiting
// for link pumps so a read blocked in the TUN driver is guaranteed to unblock.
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

// protectedDirectDialer returns the DirectDialer for PAC-direct flows: the
// engine's protected dialer, so direct flows bypass the VPN on Android. A nil
// protector means no VPN exists (CLI case): nil is returned so forwarders keep
// the default DialContext-based direct dialing with the same timeout.
func protectedDirectDialer(p SocketProtector) netstack.DirectDialer {
	if p == nil {
		return nil
	}
	d := NewProtectedDialer(p)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
}

// classifySshError maps pkg/ssh dial/handshake errors to the user-facing
// "ssh dial" class (same message the CLI produced before the split).
func classifySshError(err error) error {
	return fmt.Errorf("ssh dial: %w", err)
}
