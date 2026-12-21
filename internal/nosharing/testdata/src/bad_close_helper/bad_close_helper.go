package bad_close_helper

func wake(ch chan struct{}) { close(ch) }

// close lets the goroutine run. Both increments of n happen.
func Run() {
	n := 0
	ch := make(chan struct{})
	go func() { // want `shared memory .* written without channel transfer`
		<-ch
		n++
	}()
	wake(ch)
	n++
}
