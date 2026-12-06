package gamedig

import (
	"fmt"
	"net"
	"sync/atomic"
)

// budget is Options.MaxResponseBytes for one Query call, shared by every
// connection of every attempt (Minecraft reads TCP and UDP at once).
type budget struct {
	max  int64
	used atomic.Int64
}

// check returns an error once more than max bytes were read. A nil budget
// is unlimited.
func (b *budget) check() error {
	if b == nil || b.used.Load() <= b.max {
		return nil
	}
	return fmt.Errorf("%w: more than %d bytes", ErrResponseTooLarge, b.max)
}

// budgetConn counts the bytes read from a connection against a budget.
type budgetConn struct {
	net.Conn
	budget *budget
}

// Read fails without reading once the budget is spent, and fails instead
// of returning the data of the read that spends it.
func (c *budgetConn) Read(p []byte) (int, error) {
	if err := c.budget.check(); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.budget.used.Add(int64(n))
		if berr := c.budget.check(); berr != nil {
			return 0, berr
		}
	}
	return n, err
}
