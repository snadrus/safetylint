package good_outer_go

// The write of name happens-before the outer go. That go happens-before
// the inner go starts, so the read is not concurrent with the write.
type box struct {
	name string
}

func New(name string) *box {
	b := &box{name: name}
	go func() {
		go func() {
			_ = b.name
		}()
	}()
	return b
}

func Run() { _ = New("a") }
