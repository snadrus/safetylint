package main

import "safetylint/cmd/safetylint/testdata/glob/lib"

func main() {
	done := make(chan struct{})
	go func() {
		lib.Inc()
		close(done)
	}()
	lib.Inc()
	<-done
}
