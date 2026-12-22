package main

func main() {
	ch := make(chan int)
	done := make(chan struct{})
	go func() {
		ch = make(chan int)
		close(done)
	}()
	close(ch)
	<-done
}
