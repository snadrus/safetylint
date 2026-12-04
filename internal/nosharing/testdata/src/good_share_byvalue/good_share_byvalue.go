package good_share_byvalue

// A struct passed by value is the callee's copy. Reassigning the caller's
// variable does not mutate what the goroutine captured.
type ev struct{ ch chan int }

func retain(e ev) {
	go func() { e.ch <- 1 }()
}

func Run() {
	e := ev{ch: make(chan int, 1)}
	retain(e)
	e.ch = nil
}
