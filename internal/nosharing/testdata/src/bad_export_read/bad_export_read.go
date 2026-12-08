package bad_export_read

// N is exported. Another package can read n while inc writes it.
type Box struct{ n int }

func New() *Box {
	b := &Box{}
	go b.inc() // want `shared memory .* written without channel transfer`
	return b
}

func (b *Box) inc() { b.n++ }

func (b *Box) N() int { return b.n } // want N:"writesParams none"

func Run() { _ = New() }
