package engine

import (
	"context"
	"fmt"
	"net"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/packetsocket"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/raw"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/tun"
)

var (
	newStackRuntime = newStack
	newGVisorStack  = stack.New
	newTunEndpoint  = tun.NewTunEndpoint
)

// newStack creates the gVisor network stack attached to tunConn via a TUN
// link endpoint. Every failure returns the non-nil partial runtime after its
// idempotent close; the caller owns closing TUN before calling wait.
func newStack(ctx context.Context, tunConn net.Conn, mtu uint32) (runtime *stackRuntime, err error) {
	runtime = &stackRuntime{}
	defer func() {
		if value := recover(); value != nil {
			runtime.close()
			err = newPanicError("start", value)
		}
	}()
	runtime.link, runtime.linkDead = newTunEndpoint(ctx, tunConn, mtu)
	fail := func(err error) (*stackRuntime, error) {
		runtime.close()
		return runtime, err
	}

	runtime.stack = newGVisorStack(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{
			ipv4.NewProtocol,
			ipv6.NewProtocol,
		},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
			icmp.NewProtocol4,
			icmp.NewProtocol6,
		},
		Clock:                    tcpip.NewStdClock(),
		AllowPacketEndpointWrite: true,
		HandleLocal:              false,
		RawFactory:               raw.EndpointFactory{},
	})

	runtime.stack.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
		{Destination: header.IPv6EmptySubnet, NIC: 1},
	})

	if nicErr := runtime.stack.CreateNICWithOptions(1, packetsocket.New(runtime.link), stack.NICOptions{
		Disabled: false,
		Context:  ctx,
	}); nicErr != nil {
		return fail(fmt.Errorf("create NIC 1: %v", nicErr))
	}
	runtime.stack.SetPromiscuousMode(1, true)
	runtime.stack.SetSpoofing(1, true)

	// Enable SACK Recovery.
	{
		opt := tcpip.TCPSACKEnabled(true)
		if err := runtime.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &opt); err != nil {
			return fail(fmt.Errorf("SetTransportProtocolOption(%d, &%T(%t)): %v", tcp.ProtocolNumber, opt, opt, err))
		}
	}

	// Set default TTLs as required by socket/netstack.
	{
		opt := tcpip.DefaultTTLOption(64)
		if err := runtime.stack.SetNetworkProtocolOption(ipv4.ProtocolNumber, &opt); err != nil {
			return fail(fmt.Errorf("SetNetworkProtocolOption(%d, &%T(%d)): %v", ipv4.ProtocolNumber, opt, opt, err))
		}
		if err := runtime.stack.SetNetworkProtocolOption(ipv6.ProtocolNumber, &opt); err != nil {
			return fail(fmt.Errorf("SetNetworkProtocolOption(%d, &%T(%d)): %v", ipv6.ProtocolNumber, opt, opt, err))
		}
	}

	// Enable Receive Buffer Auto-Tuning.
	{
		opt := tcpip.TCPModerateReceiveBufferOption(true)
		if err := runtime.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &opt); err != nil {
			return fail(fmt.Errorf("SetTransportProtocolOption(%d, &%T(%t)): %v", tcp.ProtocolNumber, opt, opt, err))
		}
	}

	{
		if err := runtime.stack.SetForwardingDefaultAndAllNICs(ipv4.ProtocolNumber, true); err != nil {
			return fail(fmt.Errorf("set ipv4 forwarding: %v", err))
		}
		if err := runtime.stack.SetForwardingDefaultAndAllNICs(ipv6.ProtocolNumber, true); err != nil {
			return fail(fmt.Errorf("set ipv6 forwarding: %v", err))
		}
	}

	{
		option := tcpip.TCPModerateReceiveBufferOption(true)
		if err := runtime.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &option); err != nil {
			return fail(fmt.Errorf("set TCP moderate receive buffer: %v", err))
		}
	}
	return runtime, nil
}
