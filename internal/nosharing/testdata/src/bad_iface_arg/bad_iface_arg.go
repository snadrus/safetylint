package bad_iface_arg

import "sync"

type T struct {
	mu sync.Mutex
	n  int
}

func poke(t *T) { t.n++ }

func Run() {
	t := &T{}
	// Only this goroutine writes n. The unused mutex does not make a race.
	go poke(t)
}
