package netstack

import (
	"context"
	"errors"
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
		var err error
		switch f.proto {
		case ProtoTCP:
			err = pipe(f.local, remote)
		case ProtoUDP:
			local, ok := f.local.(*gonet.UDPConn)
			if !ok {
				return
			}
			err = serveUDPConn(local, remote, f.onAnswer)
		}
		var panicErr *lifecycle.PanicError
		if errors.As(err, &panicErr) {
			// Re-panic inside the tracked relay worker so Actor records the
			// nested PanicError as fatal and cancels the owning flow.
			panic(err)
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
