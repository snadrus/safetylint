package bad_initshare_write

type Obj struct {
	n int
}

func (o *Obj) loop() {
	o.n++
}

func New() *Obj {
	o := &Obj{n: 1}
	// n is unexported and this file writes it from one goroutine. Seeing
	// one goroutine is not a proof, so the go is reported.
	go o.loop() // want `shared memory .* written without channel transfer`
	return o
}

func (o *Obj) bump() {
	o.n++
}

func (o *Obj) loopMethod() {
	o.bump()
}

func BadMethod() {
	o := &Obj{n: 1}
	// bump runs on the goroutine started here. One goroutine in this
	// file is not a proof, so the go is reported.
	go o.loopMethod() // want `shared memory .* written without channel transfer`
}
