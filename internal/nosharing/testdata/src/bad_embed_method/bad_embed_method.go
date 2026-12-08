package bad_embed_method

// Bump is promoted. Callers of New can race with the goroutine on n.
type inner struct{ n int }

func (i *inner) Bump() { i.n++ }

type Box struct{ inner }

func New() *Box {
	b := &Box{}
	go func() { // want `shared memory .* written without channel transfer`
		b.n++
	}()
	return b
}

func Run() { _ = New() }
