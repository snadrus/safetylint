package bad_safeiface

import "safeifacelib"

// racyStore has an unguarded map: it must not satisfy the concurrent-safe
// Store contract.
type racyStore struct {
	m map[string]int
}

func (r *racyStore) Put(k string, v int) { r.m[k] = v }
func (r *racyStore) Get(k string) int    { return r.m[k] } // want Get:"writesParams none"

func New() safeifacelib.Store {
	return &racyStore{m: map[string]int{}} // want `\*racyStore is not proven safe for concurrent use but is converted to concurrent-safe interface Store`
}
