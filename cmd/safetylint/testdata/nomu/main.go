package main

type S struct{ p *int }

func (s *S) inc() { *s.p++ }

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
