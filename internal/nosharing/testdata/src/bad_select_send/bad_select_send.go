package bad_select_send

// The select sends, so the goroutine does run and increments n.
func Run() {
	n := 0
	ch := make(chan struct{})
	go func() { // want `shared memory .* written without channel transfer`
		<-ch
		n++
	}()
	select {
	case ch <- struct{}{}:
	}
	n++
}
