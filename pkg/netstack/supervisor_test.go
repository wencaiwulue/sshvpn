package netstack

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestFlowSupervisorCloseJoinsFlows(t *testing.T) {
	defer goleak.VerifyNone(t)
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
	defer goleak.VerifyNone(t)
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

func TestFlowSupervisorDoneIsNonNil(t *testing.T) {
	defer goleak.VerifyNone(t)
	supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, nil, nil)
	if supervisor.Done() == nil {
		t.Fatal("Done returned a nil channel")
	}
	select {
	case <-supervisor.Done():
		t.Fatal("Done closed before cancellation")
	default:
	}
	if err := supervisor.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-supervisor.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not close Done")
	}
}

func TestFlowSupervisorRepeatedClose(t *testing.T) {
	defer goleak.VerifyNone(t)
	supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, nil, nil)
	for call := 1; call <= 3; call++ {
		if err := supervisor.Close(); err != nil {
			t.Fatalf("Close call %d: %v", call, err)
		}
	}
	select {
	case <-supervisor.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not close Done")
	}
}

func TestFlowSupervisorConcurrentClose(t *testing.T) {
	defer goleak.VerifyNone(t)
	supervisor := NewFlowSupervisor(context.Background(), staticRouter{direct: true}, nil, nil, nil)
	const callers = 16
	results := make(chan error, callers)
	var calls sync.WaitGroup
	for range callers {
		calls.Add(1)
		go func() {
			defer calls.Done()
			results <- supervisor.Close()
		}()
	}
	calls.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent Close: %v", err)
		}
	}
	select {
	case <-supervisor.Done():
	default:
		t.Fatal("Close returned before Done closed")
	}
}

func TestFlowSupervisorParentCancellationJoinsFlows(t *testing.T) {
	defer goleak.VerifyNone(t)
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	exited := make(chan struct{})
	direct := DirectDialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(started)
		<-ctx.Done()
		close(exited)
		return nil, ctx.Err()
	})
	supervisor := NewFlowSupervisor(parent, staticRouter{direct: true}, nil, direct, nil)
	local, peer := net.Pipe()
	defer peer.Close()
	if err := supervisor.start(local, ProtoTCP, testEndpointID()); err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	select {
	case <-supervisor.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("parent cancellation did not close Done")
	}
	select {
	case <-exited:
	default:
		t.Fatal("Done closed before the flow dialer exited")
	}
	if err := supervisor.Close(); err != nil {
		t.Fatalf("Close after parent cancellation: %v", err)
	}
}
