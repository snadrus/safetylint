package main

func main() {
	ch := make(chan *int)
	var x int
	done := make(chan struct{})
	go func() {
		println(*<-ch)
		close(done)
	}()
	select {
	case ch <- &x:
		x++
	case <-make(chan bool):
	}
	<-done
}
