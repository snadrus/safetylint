package bad_atomic_value

import "sync/atomic"

// atomic.Value publishes the pointer. Both sides write the int.
func Run() {
	x := 0
	var v atomic.Value
	v.Store(&x)
	go func() { // want `shared memory .* written without channel transfer`
		p := v.Load().(*int)
		*p++
	}()
	q := v.Load().(*int)
	*q++
}
