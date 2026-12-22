package main

import "sync"

type S struct {
	mu sync.Mutex
	p  *int
}

func (s *S) inc() {
	s.mu.Lock()
	*s.p++
	s.mu.Unlock()
}

func main() {
	x := 0
	a := S{p: &x}
	b := S{p: &x}
	done := make(chan struct{})
	go func() {
		a.inc()
		close(done)
	}()
	b.inc()
	<-done
}
