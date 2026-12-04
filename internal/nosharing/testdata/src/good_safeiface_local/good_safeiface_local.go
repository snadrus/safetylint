package good_safeiface_local

// Same-package annotation: a pointer-free value implementation boxes an
// immutable copy, so the conversion obligation is met without a Fact.

//safetylint:concurrentsafe
type notifier interface { // want notifier:"concurrentSafe"
	Ping(i int) int
}

type counter struct {
	base int
}

func (c counter) Ping(i int) int { return c.base + i }

type hub struct {
	n notifier
}

func Run() {
	h := &hub{n: counter{base: 1}}
	go func() {
		for i := 0; i < 2; i++ {
			_ = h.n.Ping(i)
		}
	}()
	go func() {
		for i := 0; i < 2; i++ {
			_ = h.n.Ping(i)
		}
	}()
}
