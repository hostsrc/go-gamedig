package gamedig

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
)

// chunkConn returns reads of chunk bytes (or fewer, if the buffer is
// smaller) forever, and counts what it handed out.
type chunkConn struct {
	net.Conn
	chunk int
	read  atomic.Int64
}

func (c *chunkConn) Read(p []byte) (int, error) {
	n := min(len(p), c.chunk)
	c.read.Add(int64(n))
	return n, nil
}

func TestBudgetIsExact(t *testing.T) {
	for _, tt := range []struct {
		max, chunk int
		reads      int // reads that succeed
	}{
		{10, 5, 2},  // 5+5 fits exactly
		{10, 4, 2},  // 4+4, then only 2 left: a read of 3 bytes fails
		{10, 10, 1}, // one read of exactly max
		{10, 11, 0}, // the first read already passes max
		{0, 1, 0},
	} {
		b := &budget{max: int64(tt.max)}
		c := &budgetConn{Conn: &chunkConn{chunk: tt.chunk}, budget: b}
		buf := make([]byte, 64)
		ok := 0
		var err error
		for range 10 {
			if _, err = c.Read(buf); err != nil {
				break
			}
			ok++
		}
		if ok != tt.reads || !errors.Is(err, ErrResponseTooLarge) {
			t.Errorf("max %d chunk %d: %d reads then %v; want %d reads then ErrResponseTooLarge", tt.max, tt.chunk, ok, err, tt.reads)
		}
		if got := b.used.Load(); got > int64(tt.max) {
			t.Errorf("max %d chunk %d: used %d", tt.max, tt.chunk, got)
		}
		// The failing read asked for at most one byte past the budget.
		if got := c.Conn.(*chunkConn).read.Load(); got > int64(tt.max)+1 {
			t.Errorf("max %d chunk %d: read %d bytes from the conn", tt.max, tt.chunk, got)
		}
		if _, err := c.Read(buf); !errors.Is(err, ErrResponseTooLarge) {
			t.Errorf("read after the budget is spent: %v", err)
		}
	}
}

// Readers sharing a budget, as Minecraft's TCP and UDP readers do, never
// get more than max bytes between them.
func TestBudgetConcurrentReaders(t *testing.T) {
	const max = 100_000
	b := &budget{max: max}
	var got atomic.Int64
	var wg sync.WaitGroup
	for i := range 8 {
		c := &budgetConn{Conn: &chunkConn{chunk: 1 + i*37}, budget: b}
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 512)
			for {
				n, err := c.Read(buf)
				if err != nil {
					if !errors.Is(err, ErrResponseTooLarge) {
						t.Error(err)
					}
					return
				}
				got.Add(int64(n))
			}
		}()
	}
	wg.Wait()
	if g := got.Load(); g > max || g != b.used.Load() {
		t.Errorf("readers got %d bytes, budget counted %d, max %d", g, b.used.Load(), max)
	}
}
