package main

import "sync/atomic"

func main() {
	x := 0
	var p atomic.Pointer[int]
	p.Store(&x)
	done := make(chan struct{})
	go func() {
		*p.Load() = 2
		close(done)
	}()
	println(x)
	<-done
}
