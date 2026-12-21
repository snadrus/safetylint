package good_once_globals

import "sync"

// A package-level Once orders other package-level variables when every
// access of those variables is inside Do or after that Do returns.
var (
	selfSignedOnce sync.Once
	selfSignedCert int
	selfSignedErr  error
)

func cert() (int, error) {
	selfSignedOnce.Do(func() {
		selfSignedCert, selfSignedErr = 1, nil
	})
	return selfSignedCert, selfSignedErr
}

func Run() {
	go func() { _, _ = cert() }()
	_, _ = cert()
}
