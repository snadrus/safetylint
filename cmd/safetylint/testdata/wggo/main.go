package main

import "sync"

func main() {
	var w sync.WaitGroup
	var x int
	w.Go(func() { x++ })
	x++
	w.Wait()
}
