package good_lock_invoke

import "sync"

// Mirrors Curio paths.Local.openPath: a method holds the tied mutex across
// interface invokes (the implementation is a separate heap object that
// cannot reach the mutex) and then writes the guarded map. The hold must
// survive both a direct invoke and one inside a same-package helper.
type sink interface {
	Note(k string)
}

type nopSink struct{ pad [1]*int }

func (*nopSink) Note(string) {} // want Note:"writesParams none"

type reg struct {
	mu    sync.Mutex
	sink  sink
	items map[string]int
}

func (r *reg) add(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sink.Note(k)
	r.items[k] = 1
}

func (r *reg) addVia(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noteAll(k)
	r.items[k] = 2
}

func (r *reg) noteAll(k string) {
	r.sink.Note(k)
}

func Run() {
	r := &reg{sink: &nopSink{}, items: map[string]int{}}
	go r.add("a")
	go r.addVia("b")
}
