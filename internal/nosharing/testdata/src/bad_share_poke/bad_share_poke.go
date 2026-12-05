package bad_share_poke

import "boxlib"

func retain(b *boxlib.Box) {
	go func() { _ = b.N }()
}

func Run() {
	b := &boxlib.Box{}
	retain(b) // want `shared memory from Fact-bearing call written after share`
	boxlib.Poke(b)
}
