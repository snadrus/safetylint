package main

import "net/http"

func main() {
	var c http.Client
	done := make(chan struct{})
	go func() {
		c.Timeout++
		close(done)
	}()
	c.Timeout++
	<-done
}
