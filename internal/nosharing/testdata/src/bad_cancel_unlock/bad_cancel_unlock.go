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
	// n is written only by this goroutine. The parent does not read it.
	go func() {
		<-ctx.Done()
		c.n++
		c.mu.Unlock()
	}()
	cancel()
}
