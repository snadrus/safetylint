package bad_iface_return

// New returns the box as an interface. Bump is still the same method.
type Bumper interface{ Bump() }

type Box struct{ n int }

func New() Bumper {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func (b *Box) inc() { b.n++ }

func (b *Box) Bump() { b.n++ }

func Run() { _ = New() }
