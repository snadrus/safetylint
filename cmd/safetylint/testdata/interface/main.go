package main

type F interface{ Fill([]byte) }
type T struct{}

func (T) Fill(b []byte) { b[0]++ }

func main() {
	b := make([]byte, 1)
	var f F = T{}
	done := make(chan struct{})
	go func() {
		f.Fill(b)
		close(done)
	}()
	f.Fill(b)
	<-done
}
