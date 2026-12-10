package good_once_goro

import (
	"context"
	"sync"
	"time"
)

type Provider struct {
	startLock    sync.Once
	announceURLs []string
	latest       map[string]int
	mu           sync.Mutex
}

// Do runs this callback once, so the go starts once. announceURLs and
// latest are unexported and written only by publish.
func (p *Provider) Start(ctx context.Context) { // want Start:"writesParams none"
	p.startLock.Do(func() {
		go p.publish(ctx)
	})
}

func (p *Provider) publish(ctx context.Context) {
	p.announceURLs = p.announceURLs[:len(p.announceURLs):len(p.announceURLs)]
	p.latest["a"] = 1
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			p.latest["a"] = 2
			_ = p.announceURLs
		case <-ctx.Done():
			return
		}
	}
}

func Run() {
	p := &Provider{announceURLs: []string{"x"}, latest: map[string]int{}}
	p.Start(context.Background())
}
