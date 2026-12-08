package bad_overlap_slice

// Both workers store buf[5]. The slices overlap.
func Run() {
	buf := make([]byte, 20)
	go func() { // want `shared memory .* written without channel transfer`
		s := buf[:10]
		s[5] = 1
	}()
	go func() { // want `shared memory .* written without channel transfer`
		s := buf[5:15]
		s[0] = 2
	}()
}
