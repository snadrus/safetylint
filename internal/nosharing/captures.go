package nosharing

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// A captured variable is a spill cell. Checking only that cell misses
// the backing storage of a slice and the bindings of a stored closure.
func uncheckedCapture(v ssa.Value, parent *ssa.Function, g *ssa.Go, worker map[*ssa.Function]bool) bool {
	cell, ok := v.(*ssa.Alloc)
	if !ok || cell.Parent() != parent {
		return false
	}
	elem := fieldElemType(cell.Type())
	if _, basic := elem.Underlying().(*types.Basic); basic || isAtomicValueType(elem) {
		return mixedAtomicCapture(cell, g, worker)
	}
	switch elem.Underlying().(type) {
	case *types.Signature:
		for _, ref := range *cell.Referrers() {
			store, ok := ref.(*ssa.Store)
			if !ok || store.Addr != cell {
				continue
			}
			if mc, ok := store.Val.(*ssa.MakeClosure); ok && len(mc.Bindings) > 0 {
				// The dynamic call has no explicit pointer arguments for
				// these bindings. Require a proof before allowing it.
				return true
			}
		}
	case *types.Slice:
		for _, ref := range *cell.Referrers() {
			store, ok := ref.(*ssa.Store)
			if !ok || store.Addr != cell {
				continue
			}
			base := collectionBase(store.Val)
			if base == cell {
				continue
			}
			// The parent can retain the original slice even if it never
			// mentions the captured variable again.
			for _, acc := range collectDataAccesses(base, map[*ssa.Function]bool{parent: true}) {
				if acc.instr == store || instrBeforeGo(acc.instr, g) || instrAfterJoin(acc.instr, parent, g) {
					continue
				}
				if _, ok := acc.addr.(*ssa.IndexAddr); !ok {
					continue
				}
				if acc.write {
					return true
				}
				for fn := range worker {
					for _, fv := range closureFreeVarsBoundTo(parent, fn, cell) {
						if isWrittenIn(fv, worker, true) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// A plain load matters even if all writes in the goroutine are atomic.
// Combine the cell and its captured name before classifying either side.
func mixedAtomicCapture(cell *ssa.Alloc, g *ssa.Go, worker map[*ssa.Function]bool) bool {
	var plain, atomic bool
	scan := func(addr ssa.Value, scope map[*ssa.Function]bool) {
		for _, acc := range collectDataAccesses(addr, scope) {
			if acc.instr == g || spawnerNonConcurrent(acc, g.Parent(), g) {
				continue
			}
			if isAtomicAccess(acc) {
				atomic = true
				continue
			}
			switch acc.instr.(type) {
			case *ssa.Store, *ssa.UnOp:
				plain = true
			}
		}
	}
	scan(cell, map[*ssa.Function]bool{g.Parent(): true})
	for fn := range worker {
		for _, fv := range closureFreeVarsBoundTo(g.Parent(), fn, cell) {
			scan(fv, worker)
		}
	}
	return atomic && plain
}
