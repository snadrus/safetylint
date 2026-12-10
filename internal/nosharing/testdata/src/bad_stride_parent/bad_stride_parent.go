package bad_stride_parent

// Workers own disjoint index ranges. The parent still reads buf[0].
func Run(n int) {
	buf := make([]int, n)
	k := (n + 3) / 4
	for w := 0; w < 4; w++ {
		start := w * k
		end := min((w+1)*k, n)
		go func(start, end int) { // want `shared memory .* written without channel transfer`
			for i := start; i < end; i++ {
				buf[i] = i
			}
		}(start, end)
	}
	_ = buf[0]
}
