package bad_two_go

// Two go statements in one function both increment n.
func Run() {
	n := 0
	go func() { // want `shared memory .* written without channel transfer`
		n++
	}()
	go func() { // want `shared memory .* written without channel transfer`
		n++
	}()
}
