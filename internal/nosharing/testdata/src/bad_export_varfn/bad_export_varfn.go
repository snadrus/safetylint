package bad_export_varfn

// Do is exported. Another package can call it on the box New returns.
type Box struct{ n int }

var Do func(*Box)

func init() {
	Do = func(b *Box) { b.n++ }
}

func New() *Box {
	b := &Box{}
	go func() { // want `shared memory .* written without channel transfer`
		b.n++
	}()
	return b
}

func Run() { _ = New() }
