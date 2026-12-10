package bad_iface_arg

import "sync"

type T struct {
	mu sync.Mutex
	n  int
}

func poke(t *T) { t.n++ }

func Run() {
	t := &T{}
	// n is unexported and this is the only access. A data race needs two
	// conflicting accesses. The mutex is unused.
	go poke(t)
}
