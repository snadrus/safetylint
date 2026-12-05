package safeifacelib

import "sync"

// Store is a storage-index contract: implementations must be safe for
// concurrent use by multiple goroutines. The annotation makes invokes
// through the interface reads; every conversion into Store must supply a
// provably concurrent-safe implementation.
//
//safetylint:concurrentsafe
type Store interface { // want Store:"concurrentSafe"
	Put(k string, v int)
	Get(k string) int
}

// SafeStore guards every access with mu and derives ConcurrentSafe.
type SafeStore struct { // want SafeStore:"concurrentSafe"
	mu sync.Mutex
	m  map[string]int
}

func (s *SafeStore) Put(k string, v int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]int{}
	}
	s.m[k] = v
}

func (s *SafeStore) Get(k string) int { // want Get:"writesParams none"
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}
