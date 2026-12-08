package bad_cancel_unlock

import (
	"context"
	"sync"
)

type Counter struct {
	mu sync.Mutex
	n  int
}

func Run() {
	c := &Counter{}
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	// The increment and the Unlock run in the goroutine that did not take
	// the lock. "The other goroutine only unlocks" is not a memory-model
	// rule, so the go is reported.
	go func() { // want `shared memory .* written without channel transfer`
		<-ctx.Done()
		c.n++
		c.mu.Unlock()
	}()
	cancel()
}
