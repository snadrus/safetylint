package main

import "sync"

func main() {
	var w sync.WaitGroup
	var x int
	done := make(chan struct{})
	w.Add(1)
	go func() {
		x++
		close(done)
	}()
	w.Done()
	w.Wait()
	x++
	<-done
}
