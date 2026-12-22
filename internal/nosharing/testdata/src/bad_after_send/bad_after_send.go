package bad_after_send

// The send happens-before the receive. It does not happen-before x++.
func Run() {
	x := 0
	ch := make(chan *int, 1)
	go func() { // want `cannot rule out conflicting accesses through aliases`
		p := <-ch // want `channel receive of pointer-carrying value`
		*p++
	}()
	ch <- &x // want `channel send of pointer-carrying value`
	x++
}
