package bad_ptr_in_slice

// The slice holds &x. The goroutine writes x through that pointer.
func Run() {
	x := 0
	xs := []*int{&x}
	go func() { // want `shared memory .* written without channel transfer`
		*xs[0]++
	}()
	x++
}
