package good_safeiface

import (
	"context"
	"sync"

	"safeifacelib"
)

// Mirrors Curio lib/paths.Local: interface fields frozen at construction,
// map guarded by an RWMutex, long-lived goroutines spawned after setup.
type local struct {
	store safeifacelib.Store
	mu    sync.RWMutex
	paths map[string]int
}

func newLocal(s safeifacelib.Store) *local {
	return &local{store: s, paths: map[string]int{}}
}

func (l *local) open(ctx context.Context) {
	l.mu.Lock()
	l.paths["a"] = 1
	l.mu.Unlock()

	go l.reportHealth(ctx)
	go l.redeclare(ctx)
}

func (l *local) reportHealth(ctx context.Context) {
	for i := 0; i < 2; i++ {
		l.store.Put("health", i)
		l.mu.RLock()
		_ = l.paths["a"]
		l.mu.RUnlock()
	}
}

func (l *local) redeclare(ctx context.Context) {
	for i := 0; i < 2; i++ {
		_ = l.store.Get("health")
		l.mu.Lock()
		l.paths["b"] = i
		l.mu.Unlock()
	}
}

func Run(ctx context.Context) { // want Run:"mayShareParams param0:read" Run:"writesParams none"
	l := newLocal(&safeifacelib.SafeStore{})
	l.open(ctx)
}
