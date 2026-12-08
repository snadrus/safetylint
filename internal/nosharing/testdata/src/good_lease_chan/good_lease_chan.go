package good_lease_chan

// The index is received from the channel, used, and sent back. That send
// happens-before the next receive of the same index.
func Run() {
	tokens := make(chan int, 2)
	tokens <- 0
	tokens <- 1
	buf := make([]int, 2)
	go func() {
		idx := <-tokens
		buf[idx]++
		tokens <- idx
	}()
	go func() {
		idx := <-tokens
		buf[idx]++
		tokens <- idx
	}()
}
