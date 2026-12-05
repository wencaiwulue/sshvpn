package netstack

import (
	"context"
	"errors"
	"net"
	"testing"
)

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
