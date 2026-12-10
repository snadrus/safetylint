package good_mu_cancel

import (
	"context"
	"sync"
	"time"
)

// poolMu is held across every access of pools. ensure calls the cancel
// function from context.WithTimeout / WithCancel. That function closes the
// context's Done channel; it is not an Unlock of poolMu.
var (
	poolMu sync.Mutex
	pools  = map[string]int{}
)

func poolFor(name string, timed bool) int {
	poolMu.Lock()
	defer poolMu.Unlock()
	if v, ok := pools[name]; ok {
		return v
	}
	pools[name] = ensure(name, timed)
	return pools[name]
}

func ensure(name string, timed bool) int {
	var ctx context.Context
	var cancel context.CancelFunc
	if timed {
		ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()
	_ = ctx.Err()
	return len(name)
}

func Run() {
	go func() { _ = poolFor("a", true) }()
	_ = poolFor("b", false)
}
