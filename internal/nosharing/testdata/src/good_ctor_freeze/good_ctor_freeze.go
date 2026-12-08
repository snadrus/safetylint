package good_ctor_freeze

import "sync"

// New fills the engine, then calls a helper that spawns the loop.
// Writes in the caller are not program order at the go inside the
// helper, so the go is reported. done is still taken under mu.
type engine struct {
	names map[string]int
	order []string

	mu   sync.Mutex
	done map[string]bool
}

func New(names []string) *engine { // want New:"writesParams none"
	e := &engine{
		names: map[string]int{},
		done:  map[string]bool{},
	}
	for i, n := range names {
		e.names[n] = i
		e.order = append(e.order, n)
	}
	e.start()
	return e
}

func (e *engine) start() {
	go func() { // want `shared memory .* written without channel transfer`
		for _, n := range e.order {
			_ = e.names[n]
			e.mu.Lock()
			e.done[n] = true
			e.mu.Unlock()
		}
	}()
}

func (e *engine) Done(n string) bool { // want Done:"writesParams none"
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.done[n]
}

func Run() {
	e := New([]string{"a", "b"})
	_ = e.Done("a")
}
