package bad_cancel_relock_write

import (
	"context"
	"sync"
)

type sectorLock struct {
	cond *sync.Cond
	r    [2]uint
	w    int
	refs uint
	data int
}

func (l *sectorLock) unlock() {
	l.cond.L.Lock()
	defer l.cond.L.Unlock()
	l.r[0]--
	l.w = 0
	l.cond.Broadcast()
}

type indexLocks struct {
	lk    sync.Mutex
	locks map[int]*sectorLock
}

func (i *indexLocks) lockWith(ctx context.Context, sector int) {
	i.lk.Lock()
	slk, ok := i.locks[sector]
	if !ok {
		slk = &sectorLock{cond: sync.NewCond(&sync.Mutex{})}
		i.locks[sector] = slk
	}
	slk.refs++
	i.lk.Unlock()

	// data and refs are written only while i.lk is held, and r and w only
	// while cond.L is held. That shape is not itself a happens-before
	// edge the checker will use, so the go is reported.
	go func() { // want `shared memory .* written without channel transfer`
		<-ctx.Done()
		i.lk.Lock()
		slk.unlock()
		slk.refs--
		slk.data++
		if slk.refs == 0 {
			delete(i.locks, sector)
		}
		i.lk.Unlock()
	}()
}

func Run() {
	i := &indexLocks{locks: map[int]*sectorLock{}}
	ctx, cancel := context.WithCancel(context.Background())
	i.lockWith(ctx, 1)
	cancel()
}
