package main

import "sync"

func main() {
	var x int
	var w sync.WaitGroup
	w.Add(1)
	go func() {
		defer w.Done()
		x++
	}()
	w.Wait()
	x++
}
