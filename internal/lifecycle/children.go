package lifecycle

import "errors"

type Child interface {
	Close() error
}

// Children is confined to the owner actor's event loop.
type Children struct {
	next  uint64
	items map[uint64]Child
}

func (c *Children) Add(child Child) uint64 {
	c.next++
	if c.items == nil {
		c.items = make(map[uint64]Child)
	}
	c.items[c.next] = child
	return c.next
}

func (c *Children) Remove(id uint64) {
	delete(c.items, id)
}

func (c *Children) CloseAll() error {
	var result error
	for id, child := range c.items {
		result = errors.Join(result, child.Close())
		delete(c.items, id)
	}
	return result
}
