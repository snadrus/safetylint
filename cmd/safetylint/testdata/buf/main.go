package main

import (
	"bytes"
	"io"
)

func main() {
	b := bytes.NewReader([]byte("abc"))
	done := make(chan struct{})
	go func() {
		io.ReadAll(b)
		close(done)
	}()
	io.ReadAll(b)
	<-done
}
