package main

func main() {
	x := 0
	xs := []*int{&x}
	done := make(chan struct{})
	go func() {
		println(*xs[0])
		close(done)
	}()
	x++
	<-done
}
