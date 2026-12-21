package bad_start_twice

// Start is invoked twice. Both goroutines increment n.
type Box struct{ n int }

func (b *Box) Start() { // want Start:"mayShareParams recv:write"
	go func() { // want `shared memory .* written without channel transfer`
		b.n++
	}()
}

func Run() {
	b := &Box{}
	b.Start()
	b.Start()
}
