package good_share_loop

// The range variable is one cell overwritten each iteration. That store
// replaces which object the local names; it does not write the object that
// was just shared.
type box struct{ n int }

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	boxes := []*box{{}, {}}
	for _, b := range boxes {
		retain(b)
	}
}
