package main

type Conn struct{ n int }

func (c *Conn) ReadMessage()  { c.n++ }
func (c *Conn) WriteMessage() { c.n++ }

func main() {
	c := &Conn{}
	done := make(chan struct{})
	go func() { c.ReadMessage(); close(done) }()
	c.WriteMessage()
	<-done
}
