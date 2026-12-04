package bad_lock_invoke

import "sync"

// The guarded object itself is handed to the unknown implementation, which
// may unlock the mutex (or mutate the object): the hold must die and the
// map write after the invoke must be reported.
type sink interface {
	Note(r *reg)
}

type reg struct {
	mu    sync.Mutex
	sink  sink
	items map[string]int
}

func (r *reg) add(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sink.Note(r)
	r.items[k] = 1
}

func (r *reg) addVia(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handoff()
	r.items[k] = 2
}

func (r *reg) handoff() {
	r.sink.Note(r)
}

func Run() {
	r := &reg{items: map[string]int{}}
	go r.add("a")    // want `shared memory`
	go r.addVia("b") // want `shared memory`
}
