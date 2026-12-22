package main

import "reflect"

func main() {
	var x int
	done := make(chan struct{})
	go func() {
		reflect.ValueOf(&x).Elem().SetInt(1)
		close(done)
	}()
	reflect.ValueOf(&x).Elem().SetInt(2)
	<-done
}
