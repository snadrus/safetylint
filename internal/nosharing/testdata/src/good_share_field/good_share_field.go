package good_share_field

// Sharing the referent of a pointer field does not share the container.
// A later store to a sibling field is not a write of the referent.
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
	retain(h.p)
	h.n++
}
