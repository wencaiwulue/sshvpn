package lifecycle

import (
	"errors"
	"testing"
)

type testChild struct {
	calls  int
	result error
}

func (c *testChild) Close() error {
	c.calls++
	return c.result
}

func TestChildrenCloseAllAttemptsEveryChild(t *testing.T) {
	firstErr, secondErr := errors.New("first"), errors.New("second")
	first, second := &testChild{result: firstErr}, &testChild{result: secondErr}
	var children Children
	firstID := children.Add(first)
	secondID := children.Add(second)
	if firstID == secondID {
		t.Fatal("child IDs are not unique")
	}
	err := children.CloseAll()
	if !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
		t.Fatalf("CloseAll = %v, want both errors", err)
	}
	if first.calls != 1 || second.calls != 1 {
		t.Fatalf("Close calls = %d/%d, want 1/1", first.calls, second.calls)
	}
	if err := children.CloseAll(); err != nil {
		t.Fatalf("empty CloseAll = %v", err)
	}
}
