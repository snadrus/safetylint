package good_share_replaced

// The param is stored, then the field is replaced with a private copy
// before the goroutine starts. Definite replacement of a field is not
// a memory-model rule the checker uses, so the go is reported.
type root struct {
	tree map[string]int
}

func clone(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func Enable(obj map[string]int) { // want Enable:"writesParams none"
	r := &root{tree: obj}
	r.tree = clone(obj)
	go r.monitor() // want `shared memory .* written without channel transfer`
}

func (r *root) monitor() {
	for i := 0; i < 2; i++ {
		r.tree["k"] = i
	}
}

func Run() {
	cfg := map[string]int{"k": 0}
	Enable(cfg)
	cfg["k"] = 1 // not shared: Enable replaced its copy before spawning
}
