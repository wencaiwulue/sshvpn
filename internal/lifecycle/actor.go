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
func (a *Actor) Done() <-chan struct{}    { return a.done }
func (a *Actor) Cancel()                  { a.cancel() }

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
