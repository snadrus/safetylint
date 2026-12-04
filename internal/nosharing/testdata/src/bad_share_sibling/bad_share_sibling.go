package bad_share_sibling

type box struct{ n int }

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	a := &box{}
	retain(a) // want `shared memory from Fact-bearing call written after share`
	a.n++
}
