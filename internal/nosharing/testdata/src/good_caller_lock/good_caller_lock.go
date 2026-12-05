package good_caller_lock

import "sync"

// bumpLocked never locks. Every caller holds mu across the call, and the
// helper is unexported, so the caller's lock covers the write.
type box struct {
	mu sync.Mutex
	n  int
}

func (b *box) bumpLocked() { b.n++ }

func (b *box) bump() {
	b.mu.Lock()
	b.bumpLocked()
	b.mu.Unlock()
}

func Run() {
	b := &box{}
	go b.bump()
	b.bump()
}
