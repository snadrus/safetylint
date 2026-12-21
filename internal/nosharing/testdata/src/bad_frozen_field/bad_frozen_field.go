package bad_frozen_field

import "sync"

type S struct {
	mu sync.Mutex
	n  int
	db *int
}

func New() *S {
	x := 0
	s := &S{db: &x}
	// db is unexported. The composite write happens-before this go, and
	// the later store is this goroutine's only access of db. n is under mu.
	go func() {
		s.mu.Lock()
		s.n++
		s.mu.Unlock()
		s.db = new(int)
	}()
	return s
}

func Run() {
	_ = New()
}
