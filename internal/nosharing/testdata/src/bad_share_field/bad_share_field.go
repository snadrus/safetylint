package bad_share_field

type box struct{ n int }

type holder struct {
	p *box
	n int
}

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	h := &holder{p: &box{}}
	p := h.p
	retain(p) // want `shared memory from Fact-bearing call written after share`
	p.n++
}
