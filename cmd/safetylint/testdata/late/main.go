package main

import "sync"

func main() {
	var w sync.WaitGroup
	var x int
	done := make(chan struct{})
	w.Add(1)
	go func() {
		w.Done()
		x++
		close(done)
	}()
	w.Wait()
	x++
	<-done
}
