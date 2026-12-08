package nosharing

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// memoryModelOK accepts concurrent accesses only by a rule of the memory
// model or a documented library contract.
//
// Program order: a write that happens before the go is not concurrent with
// that goroutine, including a write in a caller before every call that
// reaches the go. Distinct fields are distinct variables, so each field is
// proved on its own. A field with no concurrent write is not a race when
// every access is in this package (the field is unexported). A field that
// still has a write is the same mutex, sync/atomic, constant element
// indexes, a channel-token index, or program order inside one goroutine.
// The goroutine this go starts counts as one execution only when the spawn
// cannot run twice on the same object. Accesses that stay in the spawning
// goroutine are ordered with each other by program order.
//
// Distinct elements of a slice also follow from the index expressions when
// those expressions are the stride or affine form. A parent access outside
// a worker's tile is refused.
//
// A channel send happens before the corresponding receive. An index that is
// received from a channel, used for the write, and sent back is that edge.
// A buffer popped and later pushed under one mutex is exclusively held
// between those two critical sections.
func memoryModelOK(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool, spawner *ssa.Function, g *ssa.Go, preShare map[*ssa.Function]bool, blockPartition bool) bool {
	if root == nil || len(accesses) == 0 {
		return false
	}
	if fieldsByProgramOrder(root, accesses, funcs, spawner, g) {
		return true
	}
	if !blockPartition && (stridePartitionOK(root, accesses) || affineRangePartitionOK(root, accesses)) {
		return true
	}
	if channelTokenLeaseOK(root, accesses, funcs) || poolHandoffOK(root, accesses, funcs, spawner, g) {
		return true
	}
	_ = preShare
	return false
}

// fieldsByProgramOrder proves each field of root. Writes that happen
// before the go are already absent from accesses.
func fieldsByProgramOrder(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool, spawner *ssa.Function, g *ssa.Go) bool {
	byField := map[int][]dataAccess{}
	for _, acc := range accesses {
		if !acc.write && isFrozenFieldAccess(root, acc, funcs) {
			continue
		}
		if acc.addr != nil && (isChanType(acc.addr.Type()) || isChanType(pointeeType(acc.addr.Type()))) {
			continue
		}
		byField[accessFieldIndex(root, acc)] = append(byField[accessFieldIndex(root, acc)], acc)
	}
	if len(byField) == 0 {
		return false
	}
	for fi, group := range byField {
		if fieldGroupProved(root, fi, group, funcs, spawner, g) {
			continue
		}
		return false
	}
	return true
}

func fieldGroupProved(root ssa.Value, fi int, group []dataAccess, funcs map[*ssa.Function]bool, spawner *ssa.Function, g *ssa.Go) bool {
	if len(group) == 0 {
		return true
	}
	// A data race needs a write. Reads of the pointer word, and reads of
	// an unexported field whose writes all happened before the go, are
	// not races. An exported field can still be written from another
	// package, which this list does not contain.
	if !accessesHaveWrite(group) {
		return fi < 0 || !fieldIsExported(root, fi)
	}
	if atomicsOnlyAccesses(group) {
		return true
	}
	if consistentMutexGuards(group, funcs) || freeStandingMutexGuards(group, funcs, false) || freeStandingMutexGuards(group, funcs, true) {
		return true
	}
	if hasTiedMutex(findStructuralGuards(root), group) || hasTiedMutex(findStructuralRWGuards(root), group) {
		return true
	}
	if constIndexPartitionOK(root, group) || rangePartitionOK(root, group) {
		return true
	}
	if channelTokenLeaseOK(root, group, funcs) {
		return true
	}
	// Replacing a concurrent-safe pointer after go races with the child's
	// use of that pointer. Those uses are method calls on the safe value
	// and are not a separate field write, so they are not in this group.
	if postGoSafeRebind(group, spawner, g) {
		return false
	}
	// The spawning goroutine never handed this field to the child.
	// Its own accesses are ordered by program order.
	if spawnerExclusive(group, spawner, g) {
		return true
	}
	// The child is the only goroutine that touches the field, and this
	// go does not run twice on the object.
	ownerField := fi
	if ownerField < 0 {
		ownerField = -2
	}
	return singleOwnerFieldOK(root, group, funcs, ownerField)
}

// spawnerExclusive reports that every access runs in the goroutine that
// executes spawner, not in the goroutine g starts.
func spawnerExclusive(group []dataAccess, spawner *ssa.Function, g *ssa.Go) bool {
	if spawner == nil || len(group) == 0 {
		return false
	}
	child := goReachable(g)
	for _, acc := range group {
		fn := acc.instr.Parent()
		if fn == nil || child[fn] || fn != spawner {
			return false
		}
	}
	return true
}

// postGoSafeRebind reports a store, after the go, of a pointer whose
// pointee the library documents as safe to share. The store itself is
// the shared variable. The child's method calls on the old pointer are
// reads of that variable.
func postGoSafeRebind(group []dataAccess, spawner *ssa.Function, g *ssa.Go) bool {
	for _, acc := range group {
		st, ok := acc.instr.(*ssa.Store)
		if !ok || !acc.write || st.Addr == nil {
			continue
		}
		if spawner != nil && acc.instr.Parent() == spawner && g != nil && instrBeforeGo(acc.instr, g) {
			continue
		}
		if isConcurrentSafeType(nil, st.Addr.Type()) {
			return true
		}
	}
	return false
}

func fieldIsExported(root ssa.Value, field int) bool {
	if root == nil || field < 0 {
		return true
	}
	t := root.Type()
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	st := structOf(t)
	if st == nil || field >= st.NumFields() {
		return true
	}
	return st.Field(field).Exported()
}
