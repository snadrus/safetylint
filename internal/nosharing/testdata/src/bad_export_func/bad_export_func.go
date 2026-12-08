package bad_export_func

// Bump is an exported function, not a method. Another package that
// received the pointer from New can call it while inc runs.
type Box struct{ n int }

func New() *Box {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func (b *Box) inc() { b.n++ }

func Bump(b *Box) { b.n++ }

func Run() { _ = New() }
