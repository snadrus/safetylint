package bad_rlock_write

import "sync"

// RLock does not exclude another RLock. Both increments of n race.
func Run() {
	var mu sync.RWMutex
	n := 0
	go func() { // want `shared memory .* written without channel transfer`
		mu.RLock()
		n++
		mu.RUnlock()
	}()
	go func() { // want `shared memory .* written without channel transfer`
		mu.RLock()
		n++
		mu.RUnlock()
	}()
}
