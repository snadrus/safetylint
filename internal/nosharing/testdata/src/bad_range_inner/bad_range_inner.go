package bad_range_inner

// Ranging the outer map still yields the shared inner map.
func Run() {
	m := map[int]map[int]int{1: {}}
	go func() { // want `shared memory .* written without channel transfer`
		for _, inner := range m {
			inner[2] = 3
		}
	}()
	m[1][2] = 4
}
