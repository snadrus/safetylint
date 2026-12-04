package good_share_sibling

// Two objects passed to the same retaining function are not aliases.
// Writing b after sharing a must not be reported as a write of a.
type box struct{ n int }

func retain(b *box) {
	go func() { _ = b.n }()
}

func Run() {
	a := &box{}
	b := &box{}
	retain(a)
	b.n++
}
