package bad_ptr_in_field

// The field holds &x. The goroutine writes x through that field.
func Run() {
	x := 0
	type box struct{ p *int }
	b := &box{p: &x}
	go func() { // want `shared memory .* written without channel transfer`
		*b.p++
	}()
	x++
}
