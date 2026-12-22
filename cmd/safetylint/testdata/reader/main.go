package main

import (
	"bytes"
	"io"
)

func main() {
	b := bytes.NewReader([]byte("abc"))
	done := make(chan struct{})
	go func() {
		b.WriteTo(io.Discard)
		close(done)
	}()
	b.WriteTo(io.Discard)
	<-done
}
