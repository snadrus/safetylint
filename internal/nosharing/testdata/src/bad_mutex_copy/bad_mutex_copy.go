package bad_mutex_copy

import "sync"

// The goroutine locks a copy of mu. n is still shared.
func Run() {
	var mu sync.Mutex
	n := 0
	go func(mu sync.Mutex) { // want `shared memory .* written without channel transfer`
		mu.Lock()
		n++
		mu.Unlock()
	}(mu)
	mu.Lock()
	n++
	mu.Unlock()
}
