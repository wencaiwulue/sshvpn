package netstack

import (
	"context"
	"errors"
	"net"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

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
				err := flow.Wait()
				var panicErr *lifecycle.PanicError
				if errors.As(err, &panicErr) {
					// A nested copier/datagram panic is a supervised fatal event,
					// not an ordinary per-flow dial/copy failure.
					panic(err)
				}
				if err != nil {
					log.Debugf("[FLOW] %s stopped: %v", Target(flow.id), err)
				}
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
