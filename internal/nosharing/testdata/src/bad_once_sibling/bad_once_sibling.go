// want package:"unverifiedGlobals bad_once_sibling"
package bad_once_sibling

import "sync"

var (
	once sync.Once
	n    int
)

func load() {
	once.Do(func() {
		n = 1 // want `write to package global n`
	})
}

func Run() {
	// This read never calls Do, so Once does not order it with the write.
	go func() { _ = n }()
	load()
}
