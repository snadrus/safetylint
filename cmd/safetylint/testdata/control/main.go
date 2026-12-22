package main

func main() {
	var x int
	done := make(chan struct{})
	go func() {
		x++
		close(done)
	}()
	x++
	<-done
}
