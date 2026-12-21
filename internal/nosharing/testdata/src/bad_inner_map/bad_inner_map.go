package bad_inner_map

// The inner map is shared. Both goroutines update the same element.
func Run() {
	m := map[int]map[int]int{1: {}}
	go func() { // want `shared memory .* written without channel transfer`
		m[1][2] = 3
	}()
	m[1][2] = 4
}
