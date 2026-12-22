package main

func main() {
	ch := make(chan int)
	done := make(chan struct{})
	go func() {
		close(ch)
		close(done)
	}()
	ch = make(chan int)
	<-done
}
