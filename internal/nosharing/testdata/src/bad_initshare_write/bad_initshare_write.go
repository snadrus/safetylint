package bad_initshare_write

type Obj struct {
	n int
}

func (o *Obj) loop() {
	o.n++
}

func New() *Obj {
	o := &Obj{n: 1}
	// n is unexported and this package never touches it outside loop.
	// Returning *Obj does not create a conflicting access.
	go o.loop()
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
	// bump runs only on this goroutine. Nothing else reads or writes n.
	go o.loopMethod()
}
