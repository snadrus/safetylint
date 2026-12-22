package main

type S struct{ p *int }

func main() {
	x := 0
	a := S{p: &x}
	b := S{p: &x}
	done := make(chan struct{})
	go func() {
		*a.p++
		close(done)
	}()
	*b.p++
	<-done
}
