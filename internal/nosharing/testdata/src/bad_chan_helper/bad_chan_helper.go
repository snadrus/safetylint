package bad_chan_helper

func wake(ch chan struct{}) { ch <- struct{}{} }

// wake sends, so the goroutine increments n while Run does too.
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
