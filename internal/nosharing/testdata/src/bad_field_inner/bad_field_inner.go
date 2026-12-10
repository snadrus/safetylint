package bad_field_inner

// The inner map lives in a struct field. Both updates race.
type box struct {
	m map[int]map[int]int
}

func Run() {
	t := &box{m: map[int]map[int]int{1: {}}}
	go func() { // want `shared memory .* written without channel transfer`
		t.m[1][2] = 3
	}()
	t.m[1][2] = 4
}
