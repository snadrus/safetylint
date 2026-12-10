package bad_initshare_write

type Obj struct {
	n int
}

func (o *Obj) loop() {
	o.n++
}

func New() *Obj {
	o := &Obj{n: 1}
	// n is unexported. The composite write happens-before this go, and
	// no other function in the package writes n on this object.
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
	// bump runs only on this goroutine. n is unexported, and this object
	// does not leave the function.
	go o.loopMethod()
}
