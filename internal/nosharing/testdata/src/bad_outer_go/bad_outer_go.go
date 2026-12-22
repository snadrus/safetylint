package bad_outer_go

// The write of name is after the outer go, so it is concurrent with the
// inner read. Transitivity does not reach a write that has not happened yet.
type box struct {
	name string
}

func New(name string) *box { // want New:"mayShareParams param0:read"
	b := &box{}
	go func() { // want `cannot rule out conflicting accesses through aliases`
		go func() { // want `shared memory .* written without channel transfer`
			_ = b.name
		}()
	}()
	b.name = name
	return b
}

func Run() { _ = New("a") }
