package bad_starstar

// pp points at p, and p points at x. The goroutine writes x.
func Run() {
	x := 0
	p := &x
	pp := &p
	go func() { // want `shared memory .* written without channel transfer`
		**pp++
	}()
	x++
}
