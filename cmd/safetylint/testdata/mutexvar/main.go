package main

import "sync"

func main() {
	var m sync.Mutex
	done := make(chan struct{})
	go func() {
		m.Lock()
		m.Unlock()
		close(done)
	}()
	m = sync.Mutex{}
	<-done
}
