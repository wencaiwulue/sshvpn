package lifecycle

import "context"

type Mailbox[T any] struct{ ch chan T }

func NewMailbox[T any](capacity int) *Mailbox[T] {
	return &Mailbox[T]{ch: make(chan T, capacity)}
}
func (m *Mailbox[T]) Send(ctx context.Context, value T) error {
	select {
	case m.ch <- value:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *Mailbox[T]) Receive() <-chan T { return m.ch }
