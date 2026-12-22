package main

import "sync/atomic"

func main() {
	var x int64
	done := make(chan struct{})
	go func() {
		println(x)
		close(done)
	}()
	atomic.AddInt64(&x, 1)
	<-done
}
