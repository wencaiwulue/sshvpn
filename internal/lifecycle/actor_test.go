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
	defer goleak.VerifyNone(t)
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
	defer goleak.VerifyNone(t)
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
