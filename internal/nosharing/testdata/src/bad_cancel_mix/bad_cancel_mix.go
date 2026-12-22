// want package:"unverifiedGlobals bad_cancel_mix"
package bad_cancel_mix

import (
	"context"
	"sync"
)

// One edge of cancel's phi is a function that unlocks mu. The call may
// unlock, so the later write is not covered by the mutex.
var (
	mu sync.Mutex
	n  int
)

func bump(leak bool) {
	mu.Lock()
	defer mu.Unlock()
	var cancel context.CancelFunc
	if leak {
		cancel = func() { mu.Unlock() }
	} else {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		_ = ctx
	}
	cancel()
	n++ // want `write to package global n`
}

func Run() {
	go bump(false)
	bump(true)
}
