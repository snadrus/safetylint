package main

func main() {
	x := 0
	var a any = &x
	done := make(chan struct{})
	go func() {
		*a.(*int)++
		close(done)
	}()
	x++
	<-done
}
