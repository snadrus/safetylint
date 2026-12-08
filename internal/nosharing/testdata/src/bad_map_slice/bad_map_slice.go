package bad_map_slice

// The slice stored in the map shares its backing array.
func Run() {
	m := map[int][]byte{1: {0}}
	go func() { // want `shared memory .* written without channel transfer`
		m[1][0] = 1
	}()
	m[1][0] = 2
}
