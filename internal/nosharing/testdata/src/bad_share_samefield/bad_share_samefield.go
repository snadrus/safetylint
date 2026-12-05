package bad_share_samefield

type box struct {
	n int
	m int
}

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	b := &box{}
	retain(b) // want `shared memory from Fact-bearing call written after share`
	b.n++
}
