package main

import "sync/atomic"

func main() {
	var x atomic.Int64
	done := make(chan struct{})
	go func() {
		x.Add(1)
		close(done)
	}()
	x = atomic.Int64{}
	<-done
}
