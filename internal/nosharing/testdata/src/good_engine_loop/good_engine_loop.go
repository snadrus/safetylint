package good_engine_loop

// names is written in New before the call that reaches the go, so that
// write happens-before the loop. seen is written only by the loop. Emit
// only sends on the channel.
type event struct {
	name string
	id   int
}

type engine struct {
	events chan event
	names  map[string]bool
	seen   map[int]bool
}

func New(names []string) *engine { // want New:"writesParams none"
	e := &engine{
		events: make(chan event, 8),
		names:  map[string]bool{},
		seen:   map[int]bool{},
	}
	for _, n := range names {
		e.names[n] = true
	}
	e.startLoop()
	return e
}

func (e *engine) startLoop() {
	go func() {
		for ev := range e.events {
			if !e.names[ev.name] {
				continue
			}
			e.seen[ev.id] = true
		}
	}()
}

func (e *engine) Emit(name string, id int) { // want Emit:"writesParams none"
	e.events <- event{name: name, id: id}
}

func Run() {
	e := New([]string{"a"})
	go e.Emit("a", 1)
	e.Emit("a", 2)
}
