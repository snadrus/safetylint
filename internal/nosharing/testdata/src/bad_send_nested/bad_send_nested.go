package bad_send_nested

func poke(ch chan struct{}) { ch <- struct{}{} }

func wake(ch chan struct{}) { poke(ch) }

// The send is two calls down. The goroutine still runs and races on n.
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
