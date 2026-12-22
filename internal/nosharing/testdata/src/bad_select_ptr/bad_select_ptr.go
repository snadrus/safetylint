package bad_select_ptr

// The select sends &x. The later increment is not ordered with *p++.
func Run() {
	x := 0
	ch := make(chan *int, 1)
	go func() { // want `cannot rule out conflicting accesses through aliases`
		p := <-ch // want `channel receive of pointer-carrying value`
		*p++
	}()
	select {
	case ch <- &x: // want `channel send of pointer-carrying value`
	}
	x++
}
