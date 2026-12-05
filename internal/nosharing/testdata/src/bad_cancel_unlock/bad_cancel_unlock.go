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
	// The increment runs while this goroutine still holds mu, and nothing
	// else touches n. Transferring Unlock is not a data race.
	go func() {
		<-ctx.Done()
		c.n++
		c.mu.Unlock()
	}()
	cancel()
}
