package main

import "sync"

var x int
var once sync.Once

func main() {
	done := make(chan struct{})
	once.Do(func() {
		go func() {
			x++
			close(done)
		}()
	})
	x++
	<-done
}
