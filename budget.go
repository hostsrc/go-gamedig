package gamedig

import (
	"fmt"
	"net"
	"sync/atomic"
)

// budget is Options.MaxResponseBytes for one Query call, shared by every
// connection of every attempt (Minecraft reads TCP and UDP at once).
type budget struct {
	max      int64
	used     atomic.Int64 // bytes handed to the protocols, at most max
	exceeded atomic.Bool
}

// check returns an error once the server sent more than max bytes. A nil
// budget is unlimited.
func (b *budget) check() error {
	if b == nil || !b.exceeded.Load() {
		return nil
	}
	return fmt.Errorf("%w: more than %d bytes", ErrResponseTooLarge, b.max)
}

// remaining is how many more bytes may be read.
func (b *budget) remaining() int64 { return b.max - b.used.Load() }

// take accounts for n bytes just read. It fails, and marks the budget
// exceeded, when they don't fit in what is left; then none are counted,
// so used never passes max.
func (b *budget) take(n int64) error {
	for {
		used := b.used.Load()
		if used+n > b.max {
			b.exceeded.Store(true)
			return b.check()
		}
		if b.used.CompareAndSwap(used, used+n) {
			return nil
		}
	}
}

// budgetConn counts the bytes read from a connection against a budget.
type budgetConn struct {
	net.Conn
	budget *budget
}

// Read reads at most one byte more than the budget has left, so a reply
// that goes past it is caught without reading further, and fails instead
// of returning the bytes of a read that doesn't fit. Concurrent readers
// each account for their read atomically after it, so the bytes returned
// over the whole query never pass max. (Reserving before a read would
// hold the budget while a read blocks and starve the other reader.)
func (c *budgetConn) Read(p []byte) (int, error) {
	if err := c.budget.check(); err != nil {
		return 0, err
	}
	if left := c.budget.remaining(); int64(len(p)) > left+1 {
		p = p[:left+1]
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		if berr := c.budget.take(int64(n)); berr != nil {
			return 0, berr
		}
	}
	return n, err
}
