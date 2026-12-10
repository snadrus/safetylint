package bad_affine_read

import "sync"

const K = 2

// Workers own disjoint tiles. The parent reads a byte of the first tile
// before Wait, which races with that worker's store.
func Run() {
	n := 4
	dst := make([]byte, n*K)
	var wg sync.WaitGroup
	c := 2
	for w := 0; w < 2; w++ {
		start := w * c
		end := min((w+1)*c, n)
		wg.Add(1)
		go func(start, end int) { // want `shared memory .* written without channel transfer`
			defer wg.Done()
			for i := start; i < end; i++ {
				s := dst[i*K : (i+1)*K]
				s[0] = 1
			}
		}(start, end)
	}
	_ = dst[0]
	wg.Wait()
}
