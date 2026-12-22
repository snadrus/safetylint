package main

func main() {
	x := 0
	xs := []*int{&x}
	done := make(chan struct{})
	go func() {
		*xs[0]++
		close(done)
	}()
	println(x)
	<-done
}
