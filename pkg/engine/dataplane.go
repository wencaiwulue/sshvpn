package engine

import (
	"context"
	"net"
	"sync"

	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/netstack"
)

// stackRuntime owns both the gVisor stack and its TUN link. A non-nil partial
// value is returned on construction failure so the root can finish rollback.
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

var closeDataPlaneFlows = func(d *dataPlane) error {
	if d == nil || d.flows == nil {
		return nil
	}
	return d.flows.Close()
}

func (d *dataPlane) closeFlows() error { return closeDataPlaneFlows(d) }

func (d *dataPlane) wait() {
	if d != nil && d.runtime != nil {
		d.runtime.wait()
	}
}

var setDataPlaneHandlers = func(plane *dataPlane) {
	plane.runtime.stack.SetTransportProtocolHandler(tcp.ProtocolNumber, plane.flows.TCPForwarder(plane.runtime.stack))
	plane.runtime.stack.SetTransportProtocolHandler(udp.ProtocolNumber, plane.flows.UDPForwarder(plane.runtime.stack))
}

func newDataPlane(ctx context.Context, runtime Runtime, prepared preparedTransport) (plane *dataPlane, err error) {
	plane = &dataPlane{}
	defer func() {
		if value := recover(); value != nil {
			err = newPanicError("start", value)
		}
	}()
	plane.runtime, err = newStackRuntime(ctx, runtime.TUN, prepared.mtu)
	if err != nil {
		return plane, err
	}
	tunnel := netstack.TunnelDialer(func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return prepared.transport.session.Open()
	})
	plane.flows = netstack.NewFlowSupervisor(ctx, prepared.router, tunnel, prepared.direct, runtime.OnDNSAnswer)
	setDataPlaneHandlers(plane)
	return plane, nil
}
