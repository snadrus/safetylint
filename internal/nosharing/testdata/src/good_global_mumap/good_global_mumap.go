package good_global_mumap

import "sync"

// Every access of these maps holds poolMu. The nth Unlock happens-before
// the return of the nth later Lock, so the maps are not raced.
// The variable initializers run before any goroutine of this package.
var (
	poolMu sync.Mutex
	pools  = map[string]int{}
	inited = map[string]error{}
)

func poolFor(name string) (int, error) {
	poolMu.Lock()
	defer poolMu.Unlock()
	if v, ok := pools[name]; ok {
		return v, nil
	}
	if err, ok := inited[name]; ok && err != nil {
		return 0, err
	}
	pools[name] = len(name)
	inited[name] = nil
	return pools[name], nil
}

func Run() {
	go func() { _, _ = poolFor("a") }()
	_, _ = poolFor("b")
}
