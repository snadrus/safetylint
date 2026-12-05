package nosharing

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// consistentMutexGuards accepts when one discovered mutex (any guardKey) is
// held at every access with a mode that covers the access. The mutex need not
// be a field of the accessed object (e.g. parent.lk guarding map entries).
func consistentMutexGuards(accesses []dataAccess, funcs map[*ssa.Function]bool) bool {
	if len(accesses) == 0 {
		return false
	}
	heldCache := map[*ssa.Function]map[ssa.Instruction]holdSet{}
	var cands []guardKey
	seen := map[guardKey]bool{}
	for _, acc := range accesses {
		fn := acc.instr.Parent()
		if fn == nil {
			return false
		}
		held, ok := heldCache[fn]
		if !ok {
			held = analyzeMustHold(fn)
			heldCache[fn] = held
		}
		for g := range held[acc.instr] {
			if !seen[g] {
				seen[g] = true
				cands = append(cands, g)
			}
		}
		// The access may sit in a helper that never locks because every
		// caller already holds the mutex (cleanupIPLocked). An unexported
		// function cannot be called from another package, so the call
		// sites in funcs are the complete set.
		for _, g := range guardsHeldByAllCallers(fn, funcs, heldCache) {
			if !seen[g] {
				seen[g] = true
				cands = append(cands, g)
			}
		}
	}
	for _, g := range cands {
		ok := true
		rw := isNamedSyncType(g.base.Type(), "RWMutex")
		if g.field >= 0 {
			if st := guardStruct(g); st != nil && g.field < st.NumFields() {
				rw = isNamedSyncType(st.Field(g.field).Type(), "RWMutex")
			}
		}
		for _, acc := range accesses {
			fn := acc.instr.Parent()
			if fn == nil {
				ok = false
				break
			}
			held := heldCache[fn]
			mode := holdModeFor(held[acc.instr], g)
			if !modeOKForAccess(mode, acc.write, rw) {
				mode = inheritHoldFromCallers(fn, g, funcs, heldCache)
				if !modeOKForAccess(mode, acc.write, rw) {
					ok = false
					break
				}
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// sameGuard reports that two must-hold keys name the same lock. Struct-field
// mutexes match by type+field (FreeVar/Param/Alloc of the same object).
// Free-standing cells match after resolveGuardBase.
func sameGuard(a, b guardKey) bool {
	if a.field != b.field {
		return false
	}
	if a.field >= 0 {
		sa, sb := guardStruct(a), guardStruct(b)
		return sa != nil && sb != nil && sa.String() == sb.String()
	}
	ra, rb := resolveGuardBase(a.base), resolveGuardBase(b.base)
	return ra != nil && rb != nil && ra == rb
}

// guardsHeldByAllCallers returns guards held at every static call and go
// of fn. Empty unless fn is unexported and never used as a value: an
// exported function, or one passed to another package, may run with no lock.
func guardsHeldByAllCallers(fn *ssa.Function, funcs map[*ssa.Function]bool, heldCache map[*ssa.Function]map[ssa.Instruction]holdSet) []guardKey {
	if fn == nil || fn.Object() == nil || fn.Object().Exported() || funcEscapes(fn) {
		return nil
	}
	var sites []holdSet
	for caller := range funcs {
		if caller == nil || caller == fn {
			continue
		}
		held, ok := heldCache[caller]
		if !ok {
			held = analyzeMustHold(caller)
			heldCache[caller] = held
		}
		for _, b := range caller.Blocks {
			for _, instr := range b.Instrs {
				c := callCommonOf(instr)
				if c == nil || c.StaticCallee() != fn {
					continue
				}
				sites = append(sites, held[instr])
			}
		}
	}
	if len(sites) == 0 {
		return nil
	}
	var out []guardKey
	for g := range sites[0] {
		if fnReleasesGuard(fn, g) {
			continue
		}
		ok := true
		for _, site := range sites[1:] {
			if holdModeFor(site, g) == 0 {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, g)
		}
	}
	return out
}

func callCommonOf(instr ssa.Instruction) *ssa.CallCommon {
	switch in := instr.(type) {
	case *ssa.Call:
		return in.Common()
	case *ssa.Defer:
		return in.Common()
	case *ssa.Go:
		return in.Common()
	default:
		return nil
	}
}

// funcEscapes reports that fn is stored, boxed, or passed as a value, so a
// caller outside the static call sites may run it.
func funcEscapes(fn *ssa.Function) bool {
	refs := fn.Referrers()
	if refs == nil {
		return false
	}
	for _, ref := range *refs {
		c := callCommonOf(ref)
		if c == nil || c.StaticCallee() != fn || c.Value == fn {
			return true
		}
	}
	return false
}

// inheritHoldFromCallers reports a must-hold inherited from every same-package
// call site when fn itself never releases that guard (caller-held lock across
// a helper such as cleanupIPLocked).
func inheritHoldFromCallers(fn *ssa.Function, g guardKey, funcs map[*ssa.Function]bool, heldCache map[*ssa.Function]map[ssa.Instruction]holdSet) holdMode {
	if fn == nil || fnReleasesGuard(fn, g) {
		return 0
	}
	return inheritHoldRec(fn, g, funcs, heldCache, map[*ssa.Function]bool{})
}

func inheritHoldRec(fn *ssa.Function, g guardKey, funcs map[*ssa.Function]bool, heldCache map[*ssa.Function]map[ssa.Instruction]holdSet, visiting map[*ssa.Function]bool) holdMode {
	if fn == nil || visiting[fn] {
		return 0
	}
	visiting[fn] = true
	var mode holdMode
	found := false
	for caller := range funcs {
		if caller == nil || caller == fn {
			continue
		}
		held, ok := heldCache[caller]
		if !ok {
			held = analyzeMustHold(caller)
			heldCache[caller] = held
		}
		for _, b := range caller.Blocks {
			for _, instr := range b.Instrs {
				var c *ssa.CallCommon
				switch in := instr.(type) {
				case *ssa.Call:
					c = in.Common()
				case *ssa.Defer:
					c = in.Common()
				default:
					continue
				}
				if c == nil || c.StaticCallee() != fn {
					continue
				}
				m := holdModeFor(held[instr], g)
				if m == 0 {
					if fnReleasesGuard(caller, g) {
						return 0
					}
					m = inheritHoldRec(caller, g, funcs, heldCache, visiting)
					if m == 0 {
						return 0
					}
				}
				if !found || m < mode {
					mode = m
				}
				found = true
			}
		}
	}
	if !found {
		return 0
	}
	return mode
}

func fnReleasesGuard(fn *ssa.Function, g guardKey) bool {
	if fn == nil {
		return true
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			call, ok := instr.(*ssa.Call)
			if !ok || call.Common() == nil {
				continue
			}
			gk, ok := lockUnlockGuard(call.Common())
			if !ok {
				continue
			}
			name := mutexMethodName(call.Common())
			if name != "Unlock" && name != "RUnlock" {
				continue
			}
			if sameGuard(gk, g) {
				return true
			}
		}
	}
	return false
}

func holdModeFor(held holdSet, g guardKey) holdMode {
	if held == nil {
		return 0
	}
	if m, ok := held[g]; ok {
		return m
	}
	for h, m := range held {
		if sameGuard(h, g) {
			return m
		}
	}
	return 0
}

// fieldMutexGuards allows different mutexes for different fields of root,
// requiring each field's accesses to be covered by one consistent mutex.
// Whole-object accesses (no field) must also be covered.
func fieldMutexGuards(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool) bool {
	if root == nil || len(accesses) == 0 {
		return false
	}
	byField := map[int][]dataAccess{}
	for _, acc := range accesses {
		if !acc.write && isFrozenFieldAccess(root, acc, funcs) {
			continue
		}
		fi := accessFieldIndex(root, acc)
		byField[fi] = append(byField[fi], acc)
	}
	if len(byField) == 0 {
		return true
	}
	for _, group := range byField {
		if atomicsOnlyAccesses(group) {
			continue
		}
		if !consistentMutexGuards(group, funcs) && !freeStandingMutexGuards(group, funcs, false) && !freeStandingMutexGuards(group, funcs, true) {
			if !hasTiedMutex(findStructuralGuards(root), group) && !hasTiedMutex(findStructuralRWGuards(root), group) {
				return false
			}
		}
	}
	return true
}

func accessFieldIndex(root ssa.Value, acc dataAccess) int {
	if i := fieldIndexFrom(root, acc.addr); i >= 0 {
		return i
	}
	if st, ok := acc.instr.(*ssa.Store); ok {
		if i := fieldIndexFrom(root, st.Addr); i >= 0 {
			return i
		}
	}
	if c, ok := acc.instr.(*ssa.Call); ok && c.Common() != nil {
		for _, arg := range c.Common().Args {
			if i := fieldIndexFrom(root, arg); i >= 0 {
				return i
			}
		}
	}
	return -1
}

// fieldIndexFrom returns the index of root's own field that cur addresses,
// walking FieldAddr chains outward: for root.diff.mu it yields diff's index
// in root's struct (the outermost hop), so nested fields group with their
// top-level field rather than colliding on inner indices.
func fieldIndexFrom(root, cur ssa.Value) int {
	rootObj := stripToObject(root)
	rootSt := namedStructOf(root.Type())
	found := -1
	for cur != nil {
		switch x := cur.(type) {
		case *ssa.FieldAddr:
			if stripToObject(x.X) == rootObj || x.X == root {
				found = x.Field
			} else if rootSt != nil && structOf(x.X.Type()) != nil && structOf(x.X.Type()).String() == rootSt.String() {
				// Same named/struct type as root (method receiver vs Alloc).
				found = x.Field
			}
			cur = x.X
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return found
			}
			cur = x.X
		case *ssa.IndexAddr:
			cur = x.X
		case *ssa.Slice:
			cur = x.X
		case *ssa.ChangeType:
			cur = x.X
		case *ssa.Convert:
			cur = x.X
		default:
			return found
		}
	}
	return found
}
