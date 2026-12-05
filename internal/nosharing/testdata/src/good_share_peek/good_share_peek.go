package good_share_peek

import "boxlib"

func retain(b *boxlib.Box) {
	go func() { _ = b.N }()
}

func Run() {
	b := &boxlib.Box{}
	retain(b)
	boxlib.Peek(b)
}
