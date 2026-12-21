package bad_atomic_target

import "sync/atomic"

// The atomic pointer publish does not cover the int it points at.
func Run() {
	x := 1
	var p atomic.Pointer[int]
	p.Store(&x)
	go func() { // want `shared memory .* written without channel transfer`
		*p.Load()++
	}()
	*p.Load()++
}
