package good_share_forward

// The callee reads the slice from a goroutine and does not mutate it.
// The caller does not write the slice after the call.
func forward(msg []byte) {
	go func() { _ = msg[0] }()
}

func Run() {
	b := []byte("hi")
	forward(b)
}
