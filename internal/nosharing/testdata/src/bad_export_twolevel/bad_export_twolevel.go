package bad_export_twolevel

// New is two returns away from the allocation. Bump is still callable.
type Box struct{ n int }

func makeBox() *Box {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func wrap() *Box { return makeBox() }

func New() *Box { return wrap() }

func (b *Box) inc() { b.n++ }

func (b *Box) Bump() { b.n++ }

func Run() { _ = New() }
