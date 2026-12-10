package bad_bare_ptr

// p and x name the same int. The goroutine writes it through p.
func Run() {
	x := 0
	p := &x
	go func() { // want `shared memory .* written without channel transfer`
		*p++
	}()
	x++
}
