package bad_export_get

// init stores the pointer before the goroutine starts, so the global
// write itself is not the race. Get still publishes it, and Bump writes n.
type Box struct{ n int }

var cur *Box

func init() {
	b := &Box{}
	cur = b
	go b.inc() // want `shared memory .* written without channel transfer`
}

func Get() *Box { return cur }

func (b *Box) inc() { b.n++ }

func (b *Box) Bump() { b.n++ }

func Run() { _ = Get() }
