package good_share_otherfield

// The goroutine only reads n. A later store to m is a different variable.
type box struct {
	n int
	m int
}

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	b := &box{}
	retain(b)
	b.m++
}
