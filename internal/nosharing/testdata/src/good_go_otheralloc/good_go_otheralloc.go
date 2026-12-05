package good_go_otheralloc

// a and b are different allocations that happen to be passed to the same
// helper. Writing b must not be reported as a write of the captured a.
type box struct{ n int }

func look(p *box) { _ = p.n }

func Run() {
	a := &box{}
	b := &box{}
	go func() { look(a) }()
	look(b)
	b.n++
}
