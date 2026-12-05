package boxlib

// Box is shared across packages so callers can see a WritesParams fact
// instead of a body.
type Box struct{ N int }

// Peek only reads. The empty fact is what tells callers this is not a write.
func Peek(b *Box) int { // want Peek:"writesParams none"
	return b.N
}

// Poke writes its only pointer parameter. That shape stays unpublished:
// callers already assume a cross-package call writes.
func Poke(b *Box) {
	b.N++
}
