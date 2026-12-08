package bad_iface_arg

import "sync"

type T struct {
	mu sync.Mutex
	n  int
}

func poke(t *T) { t.n++ }

func Run() {
	t := &T{}
	// Only this goroutine writes n. One goroutine is not a proof, so the
	// go is reported. The unused mutex does not cover the write.
	go poke(t) // want `shared memory .* written without channel transfer`
}
