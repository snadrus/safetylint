package bad_loop_revisit

// The store sits before the go in source order, so the first iteration
// happens-before its own goroutine. The same store runs again on the next
// iteration while that goroutine still writes buf[0].
func Run() {
	buf := []byte{0}
	for i := 0; i < 2; i++ {
		buf[0] = byte(i)
		if i == 0 {
			go func() { // want `shared memory .* written without channel transfer`
				buf[0]++
			}()
		}
	}
}
