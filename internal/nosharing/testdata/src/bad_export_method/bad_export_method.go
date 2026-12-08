package bad_export_method

// New hands the object to other packages while a goroutine writes n.
// Bump is exported, so those packages can call it at the same time.
type Box struct{ n int }

func New() *Box {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func (b *Box) inc() { b.n++ }

func (b *Box) Bump() { b.n++ }

func Run() {
	_ = New()
}
