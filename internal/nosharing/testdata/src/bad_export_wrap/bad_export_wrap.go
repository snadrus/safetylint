package bad_export_wrap

// makeBox is unexported, but New returns its result. Bump is exported.
type Box struct{ n int }

func makeBox() *Box {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func New() *Box { return makeBox() }

func (b *Box) inc() { b.n++ }

func (b *Box) Bump() { b.n++ }

func Run() { _ = New() }
