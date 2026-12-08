package bad_map_in_value

// Copying the struct copies the map header. The map is still shared.
type box struct{ m map[int]int }

func Run() {
	b := box{m: map[int]int{}}
	go func() { // want `shared memory .* written without channel transfer`
		b.m[1] = 2
	}()
	b.m[1] = 3
}
