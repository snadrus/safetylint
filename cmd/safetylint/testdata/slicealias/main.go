package main

func main() {
	x := make([]int, 2)
	a := x[1:]
	b := x
	done := make(chan struct{})
	go func() {
		a[0]++
		close(done)
	}()
	b[1]++
	<-done
}
