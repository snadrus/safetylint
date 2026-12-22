package main

func main() {
	ch := make(chan *int)
	var x int
	done := make(chan struct{})
	go func() {
		select {
		case p := <-ch:
			*p++
		case <-make(chan bool):
		}
		close(done)
	}()
	select {
	case ch <- &x:
		x++
	case <-make(chan bool):
	}
	<-done
}
