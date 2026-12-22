package main

func main() {
	buf := make([]int, 1)
	ch := make(chan int, 2)
	ch <- 0
	ch <- 0
	done := make(chan struct{})
	go func() {
		i := <-ch
		buf[i]++
		ch <- i
		close(done)
	}()
	i := <-ch
	buf[i]++
	ch <- i
	<-done
}
