package bad_send_wrap

func publish(ch chan *int, p *int) { ch <- p }

// publish sends &x. The goroutine and Run both increment x.
func Run() {
	x := 0
	ch := make(chan *int, 1)
	go func() {
		p := <-ch // want `channel receive of pointer-carrying value`
		*p++
	}()
	publish(ch, &x)
	x++
}
