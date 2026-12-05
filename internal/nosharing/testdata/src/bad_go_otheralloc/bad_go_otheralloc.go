package bad_go_otheralloc

type box struct{ n int }

func look(p *box) { _ = p.n }

func Run() {
	a := &box{}
	b := &box{}
	go func() { look(a) }() // want `shared memory`
	look(b)
	a.n++
}
