// want package:"unverifiedGlobals bad_global_mumap"
package bad_global_mumap

import "sync"

var (
	poolMu sync.Mutex
	pools  = map[string]int{}
)

func poolFor(name string) int {
	poolMu.Lock()
	defer poolMu.Unlock()
	pools[name] = 1 // want `write to package global pools`
	return pools[name]
}

func Run() {
	go func() { _ = poolFor("a") }()
	// This write does not hold poolMu.
	pools["b"] = 2 // want `write to package global pools`
}
