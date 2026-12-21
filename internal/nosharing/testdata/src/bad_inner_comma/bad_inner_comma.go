package bad_inner_comma

// The comma-ok lookup still names the inner map. Both updates race.
func Run() {
	m := map[int]map[int]int{1: {}}
	go func() { // want `shared memory .* written without channel transfer`
		if inner, ok := m[1]; ok {
			inner[2] = 3
		}
	}()
	if inner, ok := m[1]; ok {
		inner[2] = 4
	}
}
