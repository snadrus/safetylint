package bad_caller_lock

import "sync"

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
	go b.bump() // want `shared memory`
	b.bumpLocked()
}
