package bad_safeiface_assert

//safetylint:concurrentsafe
type notifier interface { // want notifier:"concurrentSafe"
	Ping(i int) int
}

// Asserting an arbitrary value into the concurrent-safe interface cannot
// carry a proof: the concrete type is unknown here.
func FromAny(v any) notifier { // want FromAny:"writesParams none"
	return v.(notifier) // want `any is not proven safe for concurrent use but is converted to concurrent-safe interface notifier`
}
