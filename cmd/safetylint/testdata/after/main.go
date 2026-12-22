package main

import "context"

func main() {
	var x int
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	context.AfterFunc(ctx, func() {
		x++
		close(done)
	})
	cancel()
	x++
	<-done
}
