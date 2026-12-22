package main

import "sync"

var once sync.Once
var x int

func inc() { once.Do(func() {}); x++ }

func main() {
	done := make(chan struct{})
	go func() {
		inc()
		close(done)
	}()
	inc()
	<-done
}
