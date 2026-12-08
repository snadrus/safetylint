package bad_ptr_in_map

// The map holds &x. The goroutine writes x through that entry.
func Run() {
	x := 0
	m := map[int]*int{0: &x}
	go func() { // want `shared memory .* written without channel transfer`
		*m[0]++
	}()
	x++
}
