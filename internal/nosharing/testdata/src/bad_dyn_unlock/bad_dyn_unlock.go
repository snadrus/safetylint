// want package:"unverifiedGlobals bad_dyn_unlock"
package bad_dyn_unlock

import "sync"

// call invokes a func value this package defined. That function can name mu
// without receiving it, so the lock is not held for the write of n.
var (
	mu sync.Mutex
	n  int
)

func call(f func()) { f() }

func bump() {
	mu.Lock()
	defer mu.Unlock()
	call(func() { mu.Unlock() })
	n++ // want `write to package global n`
}

func Run() {
	go bump()
	bump()
}
