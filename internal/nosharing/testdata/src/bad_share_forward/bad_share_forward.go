package bad_share_forward

func forward(msg []byte) {
	go func() { _ = msg[0] }()
}

func Run() {
	b := []byte("hi")
	forward(b) // want `shared memory from Fact-bearing call written after share`
	b[0] = 'x'
}
