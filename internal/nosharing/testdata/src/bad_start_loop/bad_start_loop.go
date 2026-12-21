package bad_start_loop

// The loop runs the go twice on the same box.
type Box struct{ n int }

func (b *Box) Start() { // want Start:"mayShareParams recv:write"
	go func() { // want `shared memory .* written without channel transfer`
		b.n++
	}()
}

func Run() {
	b := &Box{}
	for range 2 {
		b.Start()
	}
}
