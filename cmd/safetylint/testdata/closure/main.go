package main

func main() {
	x := 0
	f := func() { x++ }
	done := make(chan struct{})
	go func() {
		f()
		close(done)
	}()
	f()
	<-done
}
