package bad_export_val

// Set takes Box by value, so the map header is copied and the element
// write still hits the map New's goroutine updates.
type Box struct{ m map[int]int }

func New() *Box {
	b := &Box{m: map[int]int{}}
	go func() { // want `shared memory .* written without channel transfer`
		b.m[1] = 2
	}()
	return b
}

func (b Box) Set() { b.m[1] = 3 }

func Run() { _ = New() }
