package nosharing

import (
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

// isWrittenIn reports whether the object identified by root is written inside
// any of the given functions. Writes to separately heap-allocated objects
// reached only by loading pointer/map/slice/chan/interface fields of root do
// not count — those are different objects (evaluate them if they are shared
// roots themselves). If pessimisticCall is true, passing root's own address
// to an unknown/cross-package function counts as a write unless a WritesParams
// Fact says otherwise.
func isWrittenIn(root ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool) bool {
	return isWrittenInPass(nil, root, funcs, pessimisticCall)
}

func (a *analyzer) writtenIn(root ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool) bool {
	var pass *analysis.Pass
	if a != nil {
		pass = a.pass
	}
	return isWrittenInPass(pass, root, funcs, pessimisticCall)
}

func isWrittenInPass(pass *analysis.Pass, root ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool) bool {
	return isWrittenInVisiting(pass, root, funcs, pessimisticCall, map[*ssa.Function]bool{})
}

func isWrittenInVisiting(pass *analysis.Pass, root ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool, visiting map[*ssa.Function]bool) bool {
	// Globals do not track Referrers; scan instructions directly.
	if gl, ok := root.(*ssa.Global); ok {
		return globalWrittenIn(pass, gl, funcs, pessimisticCall)
	}
	derived := deriveOwnAddrs(root, funcs)
	for v := range derived {
		if valueWrittenVisiting(pass, v, funcs, pessimisticCall, visiting) {
			return true
		}
	}
	return false
}

func globalWrittenIn(pass *analysis.Pass, gl *ssa.Global, funcs map[*ssa.Function]bool, pessimisticCall bool) bool {
	derived := deriveOwnAddrs(gl, funcs)
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Store:
					if derived[in.Addr] {
						return true
					}
				case *ssa.MapUpdate:
					if derived[in.Map] {
						return true
					}
				case *ssa.Call:
					for _, arg := range in.Common().Args {
						if derived[arg] && writeViaCall(pass, in.Common(), arg, pessimisticCall) {
							return true
						}
					}
					if argOrRecvIs(in.Common(), gl) && writeViaCall(pass, in.Common(), gl, pessimisticCall) {
						return true
					}
					if pessimisticCall && argOrRecvIs(in.Common(), gl) && in.Common().StaticCallee() == nil {
						return true
					}
				case *ssa.Defer:
					if pessimisticCall && argOrRecvIs(in.Common(), gl) {
						return true
					}
				}
			}
		}
	}
	return false
}

// isWrittenAfterGo reports whether root may be written concurrently from
// outside the goroutine: any write in a non-goroutine function other than
// the spawner, or a write in the spawner that is not proven to happen
// before the go statement.
// valueSnapshotReadOnly reports that root is a non-pointer struct/array
// value whose only spawner-side writes after go are whole-cell reassignments
// (not field stores). Used for Broadcast-style map-lookup captures.
func valueSnapshotReadOnly(root ssa.Value, spawner *ssa.Function, g *ssa.Go) bool {
	if root == nil || spawner == nil || g == nil {
		return false
	}
	switch root.(type) {
	case *ssa.FreeVar, *ssa.Alloc:
	default:
		return false
	}
	t := types.Unalias(root.Type())
	// Closure FreeVars for address-taken locals are often *T pointing at a
	// heap cell that holds the struct value T.
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	ut := t.Underlying()
	switch ut.(type) {
	case *types.Struct, *types.Array:
	default:
		return false
	}
	return onlyWholeValueReassignAfterGo(root, spawner, g)
}

// loopLocalCellOK reports that root is (or is a FreeVar of) an Alloc that
// dominates g inside a loop: each iteration allocates a fresh cell. Post-go
// whole-cell stores in the spawner rebind the next iteration and do not
// race with this capture. Field/index stores after go fail the proof.
func loopLocalCellOK(root ssa.Value, spawner *ssa.Function, g *ssa.Go) bool {
	if root == nil || spawner == nil || g == nil {
		return false
	}
	var alloc *ssa.Alloc
	switch v := root.(type) {
	case *ssa.Alloc:
		alloc = v
	case *ssa.FreeVar:
		cells := closureBindingCells(spawner, v)
		if len(cells) != 1 {
			return false
		}
		a, ok := cells[0].(*ssa.Alloc)
		if !ok {
			return false
		}
		alloc = a
	default:
		return false
	}
	ab := alloc.Block()
	gb := g.Block()
	if ab == nil || gb == nil || !blockInCycle(ab) {
		return false
	}
	if !dominatesInstr(alloc, g) {
		return false
	}
	// Same strongly-connected component: go is in the loop that reallocates.
	if !ab.Dominates(gb) && ab != gb {
		return false
	}
	derived := deriveOwnAddrs(alloc, map[*ssa.Function]bool{spawner: true})
	for v := range derived {
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			if ref.Parent() != spawner || ref == g {
				continue
			}
			st, ok := ref.(*ssa.Store)
			if !ok {
				continue
			}
			if !dominatesInstr(g, st) {
				continue
			}
			switch st.Addr.(type) {
			case *ssa.FieldAddr, *ssa.IndexAddr:
				return false
			}
		}
	}
	return true
}

func onlyWholeValueReassignAfterGo(root ssa.Value, fn *ssa.Function, g *ssa.Go) bool {
	goBlock := g.Block()
	goIdx := instrIndex(goBlock, g)
	derived := deriveOwnAddrs(root, map[*ssa.Function]bool{fn: true})
	saw := false
	for v := range derived {
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			if ref.Parent() != fn {
				continue
			}
			st, ok := ref.(*ssa.Store)
			if !ok || st.Addr != v {
				// Any non-store write-like use after go fails the snapshot shape.
				if isWriteInstr(ref, v) {
					rb := ref.Block()
					ri := instrIndex(rb, ref)
					if rb == goBlock && ri < goIdx {
						continue
					}
					if rb != goBlock && rb.Dominates(goBlock) && !blockInCycle(rb) {
						continue
					}
					return false
				}
				continue
			}
			// Field/index stores mutate the snapshot in place — not a reassignment.
			switch st.Addr.(type) {
			case *ssa.FieldAddr, *ssa.IndexAddr:
				rb := st.Block()
				ri := instrIndex(rb, st)
				if rb == goBlock && ri < goIdx {
					continue
				}
				if rb != goBlock && rb.Dominates(goBlock) && !blockInCycle(rb) {
					continue
				}
				return false
			}
			rb := st.Block()
			ri := instrIndex(rb, st)
			if rb == goBlock && ri < goIdx {
				continue
			}
			if rb != goBlock && rb.Dominates(goBlock) && !blockInCycle(rb) {
				continue
			}
			saw = true
		}
	}
	return saw
}

// goroutineAccessesAreDead reports that every access to root inside goro
// is dominated by a receive on a channel that this package never sends
// on or closes. Those accesses do not execute, so they are not a race.
func goroutineAccessesAreDead(root ssa.Value, goro, all map[*ssa.Function]bool) bool {
	if root == nil || len(goro) == 0 {
		return false
	}
	accs := collectDataAccessesDeep(root, goro, map[ssa.Value]bool{})
	if len(accs) == 0 {
		// Alias of an object the goroutine only reaches after a receive
		// that never arrives. The goroutine does not touch this value.
		return goroutineBlocksOnUnsent(goro, all)
	}
	for _, acc := range accs {
		if !accessCanRace(acc) {
			continue
		}
		if !accessAfterUnsentRecv(acc, all) {
			return false
		}
	}
	// Every data access is after a receive that never arrives, or the
	// goroutine only loads the pointer to reach that receive.
	return true
}

// accessCanRace reports an access of a data field. A load of the pointer
// spill, or of a channel field, is how the goroutine reaches its receive;
// it does not conflict with a later field write that never runs.
func accessCanRace(acc dataAccess) bool {
	if isChanFieldAccess(acc) {
		return false
	}
	if _, ok := acc.instr.(*ssa.UnOp); ok && fieldAddrOf(acc.addr) == nil {
		return false
	}
	return true
}

func accessAfterUnsentRecv(acc dataAccess, funcs map[*ssa.Function]bool) bool {
	fn := acc.instr.Parent()
	if fn == nil || acc.instr == nil {
		return false
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ch := recvChanOf(instr)
			if ch == nil || !dominatesInstr(instr, acc.instr) {
				continue
			}
			if channelNeverSent(ch, funcs) {
				return true
			}
		}
	}
	return false
}

// goroutineBlocksOnUnsent reports that every goroutine function receives
// on an entry-block channel this package never sends on. Later code in
// that goroutine does not run.
func goroutineBlocksOnUnsent(goro, all map[*ssa.Function]bool) bool {
	saw := false
	for fn := range goro {
		if fn == nil || len(fn.Blocks) == 0 {
			continue
		}
		blocked := false
		for _, instr := range fn.Blocks[0].Instrs {
			ch := recvChanOf(instr)
			if ch == nil || !channelNeverSent(ch, all) {
				continue
			}
			blocked = true
			break
		}
		if !blocked {
			return false
		}
		saw = true
	}
	return saw
}

func recvChanOf(instr ssa.Instruction) ssa.Value {
	u, ok := instr.(*ssa.UnOp)
	if !ok || u.Op != token.ARROW {
		return nil
	}
	return u.X
}

// channelNeverSent reports that every make flowing to ch is local to this
// package and has no send, close, or escape to another package.
func channelNeverSent(ch ssa.Value, funcs map[*ssa.Function]bool) bool {
	makes := makesReaching(ch, funcs, map[ssa.Value]bool{})
	if len(makes) == 0 {
		return false
	}
	for _, mk := range makes {
		if makeIsSentOrEscapes(mk, funcs) {
			return false
		}
	}
	return true
}

func makesReaching(v ssa.Value, funcs map[*ssa.Function]bool, seen map[ssa.Value]bool) []*ssa.MakeChan {
	if v == nil || seen[v] {
		return nil
	}
	seen[v] = true
	if mk, ok := v.(*ssa.MakeChan); ok {
		return []*ssa.MakeChan{mk}
	}
	switch x := v.(type) {
	case *ssa.UnOp:
		if x.Op == token.MUL {
			return makesStoredAt(x.X, funcs, seen)
		}
	case *ssa.ChangeType:
		return makesReaching(x.X, funcs, seen)
	case *ssa.Convert:
		return makesReaching(x.X, funcs, seen)
	case *ssa.Phi:
		var out []*ssa.MakeChan
		for _, e := range x.Edges {
			out = append(out, makesReaching(e, funcs, seen)...)
		}
		return out
	}
	return nil
}

func makesStoredAt(addr ssa.Value, funcs map[*ssa.Function]bool, seen map[ssa.Value]bool) []*ssa.MakeChan {
	var out []*ssa.MakeChan
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok || !sameChannelAddr(st.Addr, addr, funcs) {
					continue
				}
				out = append(out, makesReaching(st.Val, funcs, seen)...)
			}
		}
	}
	return out
}

func sameChannelAddr(a, b ssa.Value, funcs map[*ssa.Function]bool) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b || stripToObject(a) == stripToObject(b) {
		return true
	}
	fa, oka := a.(*ssa.FieldAddr)
	fb, okb := b.(*ssa.FieldAddr)
	if !oka || !okb || fa.Field != fb.Field {
		return false
	}
	return sameObjectValue(fa.X, fb.X, funcs)
}

func sameObjectValue(a, b ssa.Value, funcs map[*ssa.Function]bool) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b || stripToObject(a) == stripToObject(b) {
		return true
	}
	if p, ok := stripToObject(a).(*ssa.Parameter); ok && soleCallerAlloc(p, funcs) == stripToObject(b) {
		return true
	}
	if p, ok := stripToObject(b).(*ssa.Parameter); ok && soleCallerAlloc(p, funcs) == stripToObject(a) {
		return true
	}
	return false
}

func makeIsSentOrEscapes(mk *ssa.MakeChan, funcs map[*ssa.Function]bool) bool {
	if mk == nil {
		return true
	}
	derived := deriveAddrs(mk, funcs)
	// Stores of the make into a field: loads of that field are the same channel.
	for v := range derived {
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			st, ok := ref.(*ssa.Store)
			if !ok || st.Val != v {
				continue
			}
			for u := range loadsOfAddr(st.Addr, funcs) {
				derived[u] = true
			}
		}
	}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Send:
					if derived[in.Chan] || derived[stripToObject(in.Chan)] {
						return true
					}
				case *ssa.Call:
					if callSendsOrEscapesChan(in.Common(), derived, fn) {
						return true
					}
				case *ssa.Defer:
					if callSendsOrEscapesChan(in.Common(), derived, fn) {
						return true
					}
				}
			}
		}
	}
	return false
}

func loadsOfAddr(addr ssa.Value, funcs map[*ssa.Function]bool) map[ssa.Value]bool {
	out := map[ssa.Value]bool{}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				u, ok := instr.(*ssa.UnOp)
				if !ok || u.Op != token.MUL {
					continue
				}
				if sameChannelAddr(u.X, addr, funcs) {
					out[u] = true
				}
			}
		}
	}
	return out
}

func callSendsOrEscapesChan(c *ssa.CallCommon, derived map[ssa.Value]bool, caller *ssa.Function) bool {
	if c == nil {
		return false
	}
	if !c.IsInvoke() {
		if b, ok := c.Value.(*ssa.Builtin); ok && b.Name() == "close" {
			for _, arg := range c.Args {
				if derived[arg] || derived[stripToObject(arg)] {
					return true
				}
			}
		}
	}
	cal := c.StaticCallee()
	for _, arg := range c.Args {
		if !derived[arg] && !derived[stripToObject(arg)] {
			continue
		}
		if cal == nil || cal.Pkg != caller.Pkg {
			return true
		}
	}
	return false
}

func isWrittenAfterGo(root ssa.Value, spawner *ssa.Function, g *ssa.Go, all []*ssa.Function, goro map[*ssa.Function]bool) bool {
	if isWrittenAfterGoValue(root, spawner, g, all, goro) {
		return true
	}
	// start() returns the alloc the goroutine captured. The caller's
	// t.TF = fn is a write of that same object, under a different SSA value.
	fset := map[*ssa.Function]bool{}
	for _, f := range all {
		if f != nil {
			fset[f] = true
		}
	}
	for _, alias := range returnValueAliases(root, fset) {
		if alias == nil || alias == root {
			continue
		}
		if isWrittenAfterGoValue(alias, spawner, g, all, goro) {
			return true
		}
	}
	return false
}

func isWrittenAfterGoValue(root ssa.Value, spawner *ssa.Function, g *ssa.Go, all []*ssa.Function, goro map[*ssa.Function]bool) bool {
	for _, f := range all {
		if f == nil || goro[f] {
			continue
		}
		if f == spawner {
			continue
		}
		if isWrittenIn(root, map[*ssa.Function]bool{f: true}, true) {
			return true
		}
	}
	// Within the spawner: only writes that may run after / concurrent with go.
	return hasWriteNotBefore(root, spawner, g)
}

func hasWriteNotBefore(root ssa.Value, fn *ssa.Function, g *ssa.Go) bool {
	if fn == nil {
		return false
	}
	goBlock := g.Block()
	goIdx := instrIndex(goBlock, g)

	// Globals: scan instructions (no Referrers).
	if gl, ok := root.(*ssa.Global); ok {
		for _, b := range fn.Blocks {
			for i, instr := range b.Instrs {
				if !isWriteInstr(instr, gl) {
					continue
				}
				if b == goBlock && i < goIdx {
					continue
				}
				if b != goBlock && b.Dominates(goBlock) && !blockInCycle(b) {
					continue
				}
				return true
			}
		}
		return false
	}

	derived := deriveOwnAddrs(root, map[*ssa.Function]bool{fn: true})
	for v := range derived {
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			if ref.Parent() != fn {
				continue
			}
			if !isWriteInstr(ref, v) {
				continue
			}
			rb := ref.Block()
			ri := instrIndex(rb, ref)
			if rb == goBlock && ri < goIdx {
				continue // clearly before go
			}
			if rb != goBlock && rb.Dominates(goBlock) && !blockInCycle(rb) {
				continue // dominates go and not in a loop
			}
			return true
		}
	}
	return false
}

// deriveAddrs collects addresses/values derived from root within funcs.
// It scans instructions directly (rather than walking Referrers) so that
// Global roots, which do not track referrers, are handled uniformly.
// Growth is capped to avoid pathological alias explosion on large packages.
const maxDeriveAddrs = 4096

func deriveAddrs(root ssa.Value, funcs map[*ssa.Function]bool) map[ssa.Value]bool {
	out := map[ssa.Value]bool{root: true}
	for changed := true; changed; {
		changed = false
		if len(out) >= maxDeriveAddrs {
			break
		}
		for fn := range funcs {
			if fn == nil {
				continue
			}
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					v, ok := instr.(ssa.Value)
					if !ok || out[v] {
						continue
					}
					if derivesFrom(instr, out) {
						out[v] = true
						changed = true
						if len(out) >= maxDeriveAddrs {
							return out
						}
					}
				}
			}
		}
	}
	return out
}

func derivesFrom(instr ssa.Instruction, set map[ssa.Value]bool) bool {
	switch in := instr.(type) {
	case *ssa.Call:
		return reflectedAlias(in, set)
	case *ssa.FieldAddr:
		// A value parameter is copied into a local before its fields are
		// used. Map, slice, and pointer fields of that copy are the same
		// variables as the caller's.
		if set[in.X] {
			return true
		}
		return refFieldOfCopiedStruct(in, set)
	case *ssa.IndexAddr:
		return set[in.X]
	case *ssa.Slice:
		return set[in.X]
	case *ssa.UnOp:
		return set[in.X]
	case *ssa.Field:
		return set[in.X]
	case *ssa.Index:
		return set[in.X]
	case *ssa.Lookup:
		// m[k][j] = v updates the inner map, which is still m's memory.
		// A pointer, chan, or interface element is a different object.
		return lookupStaysWithCollection(in) && set[in.X]
	case *ssa.ChangeType, *ssa.Convert, *ssa.MakeInterface, *ssa.TypeAssert:
		for _, op := range instr.Operands(nil) {
			if op != nil && *op != nil && set[*op] {
				return true
			}
		}
	case *ssa.Extract:
		return set[in.Tuple]
	}
	return false
}

// deriveOwnAddrs is like deriveAddrs but stops at pointer, channel, and
// interface loads: those are different objects (*sql.DB, a channel, an
// interface value). Map and slice element operations through a field of
// root stay attributed to root — p.latest[k] = v races with another
// goroutine's use of that same map. Field addresses themselves stay
// in-set so stores that replace the pointer or header still count.
func deriveOwnAddrs(root ssa.Value, funcs map[*ssa.Function]bool) map[ssa.Value]bool {
	out := map[ssa.Value]bool{root: true}
	for changed := true; changed; {
		changed = false
		for fn := range funcs {
			if fn == nil {
				continue
			}
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					v, ok := instr.(ssa.Value)
					if !ok || out[v] {
						continue
					}
					if derivesFromOwn(instr, out) {
						out[v] = true
						changed = true
					}
				}
			}
		}
	}
	return out
}

// refFieldOfCopiedStruct is a field address of a local that a struct
// value from set was stored into. Only reference fields alias the
// original; an int field of a value copy is a different variable.
func refFieldOfCopiedStruct(fa *ssa.FieldAddr, set map[ssa.Value]bool) bool {
	al, ok := fa.X.(*ssa.Alloc)
	if !ok || al.Referrers() == nil || !referenceType(fieldElemType(fa.Type())) {
		return false
	}
	for _, ref := range *al.Referrers() {
		st, ok := ref.(*ssa.Store)
		if !ok || st.Addr != al || !set[st.Val] {
			continue
		}
		// Only a copy of the parameter itself. A value received from a
		// channel, or loaded from a field, is a different variable.
		if _, isParam := st.Val.(*ssa.Parameter); isParam {
			return true
		}
	}
	return false
}

func fieldElemType(t types.Type) types.Type {
	if p, ok := t.(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func referenceType(t types.Type) bool {
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Map, *types.Slice, *types.Pointer, *types.Chan, *types.Interface, *types.Signature:
		return true
	}
	return false
}

func derivesFromOwn(instr ssa.Instruction, set map[ssa.Value]bool) bool {
	switch in := instr.(type) {
	case *ssa.Call:
		return reflectedAlias(in, set)
	case *ssa.FieldAddr:
		return set[in.X]
	case *ssa.IndexAddr:
		return set[in.X]
	case *ssa.Field:
		return set[in.X]
	case *ssa.Index:
		return set[in.X]
	case *ssa.Lookup:
		return lookupStaysWithCollection(in) && set[in.X]
	case *ssa.UnOp:
		if in.Op != token.MUL {
			return set[in.X]
		}
		// Pointer, chan, and interface loads are a different object.
		// Map and slice loads stay: element updates belong to root.
		if fieldAddrOfSeparateRef(in.X) {
			return false
		}
		return set[in.X]
	case *ssa.Slice:
		// Slicing a slice/string header in-object stays related; the backing
		// array is separate but header mutation is via the slice value.
		return set[in.X]
	case *ssa.ChangeType, *ssa.Convert, *ssa.MakeInterface, *ssa.TypeAssert:
		for _, op := range instr.Operands(nil) {
			if op != nil && *op != nil && set[*op] {
				return true
			}
		}
	case *ssa.Extract:
		return set[in.Tuple]
	}
	return false
}

// lookupStaysWithCollection reports that a map lookup's result is still
// the map's memory: an inner map, or a slice whose backing array the map
// holds. Comma-ok lookups yield (value, ok); only the value is tested.
// Pointer, channel, and interface elements are different objects.
func lookupStaysWithCollection(in *ssa.Lookup) bool {
	if in == nil {
		return false
	}
	t := in.Type()
	if in.CommaOk {
		tup, ok := t.(*types.Tuple)
		if !ok || tup.Len() == 0 {
			return false
		}
		t = tup.At(0).Type()
	}
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Map, *types.Slice:
		return true
	}
	return false
}

func fieldAddrOfIndirect(v ssa.Value) bool {
	fa, ok := v.(*ssa.FieldAddr)
	if !ok || fa.X == nil {
		return false
	}
	st, ok := underlyingStruct(fa.X.Type())
	if !ok || fa.Field < 0 || fa.Field >= st.NumFields() {
		return false
	}
	return typeIsIndirect(st.Field(fa.Field).Type())
}

// fieldAddrOfSeparateRef reports a field address whose load is a pointer,
// channel, or interface — not a map or slice header. Map and slice
// elements are still this object's shared memory.
func fieldAddrOfSeparateRef(v ssa.Value) bool {
	fa, ok := v.(*ssa.FieldAddr)
	if !ok || fa.X == nil {
		return false
	}
	st, ok := underlyingStruct(fa.X.Type())
	if !ok || fa.Field < 0 || fa.Field >= st.NumFields() {
		return false
	}
	return typeIsSeparateRef(st.Field(fa.Field).Type())
}

func typeIsSeparateRef(t types.Type) bool {
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Chan, *types.Interface:
		return true
	}
	return false
}

func underlyingStruct(t types.Type) (*types.Struct, bool) {
	if t == nil {
		return nil, false
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	return st, ok
}

func typeIsIndirect(t types.Type) bool {
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Map, *types.Slice, *types.Chan, *types.Interface:
		return true
	}
	return false
}

func valueWritten(v ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool) bool {
	return valueWrittenVisiting(nil, v, funcs, pessimisticCall, map[*ssa.Function]bool{})
}

func valueWrittenVisiting(pass *analysis.Pass, v ssa.Value, funcs map[*ssa.Function]bool, pessimisticCall bool, visiting map[*ssa.Function]bool) bool {
	refs := v.Referrers()
	if refs == nil {
		return false
	}
	for _, ref := range *refs {
		fn := ref.Parent()
		if fn != nil && funcs != nil && !funcs[fn] {
			continue
		}
		switch in := ref.(type) {
		case *ssa.Store:
			if in.Addr == v {
				return true
			}
		case *ssa.MapUpdate:
			if in.Map == v {
				return true
			}
		case *ssa.Call:
			if writeViaCallVisiting(pass, in.Common(), v, pessimisticCall, visiting) {
				return true
			}
		case *ssa.Defer:
			if writeViaCallVisiting(pass, in.Common(), v, pessimisticCall, visiting) {
				return true
			}
		case *ssa.Go:
			if writeViaCallVisiting(pass, in.Common(), v, pessimisticCall, visiting) {
				return true
			}
		}
	}
	return false
}

func writeViaCall(pass *analysis.Pass, c *ssa.CallCommon, v ssa.Value, pessimistic bool) bool {
	return writeViaCallVisiting(pass, c, v, pessimistic, map[*ssa.Function]bool{})
}

func writeViaCallVisiting(pass *analysis.Pass, c *ssa.CallCommon, v ssa.Value, pessimistic bool, visiting map[*ssa.Function]bool) bool {
	if isBuiltin(c, "append") {
		return len(c.Args) > 0 && c.Args[0] == v
	}
	if isBuiltin(c, "copy") {
		return len(c.Args) > 0 && c.Args[0] == v
	}
	if isBuiltin(c, "clear") {
		return len(c.Args) > 0 && c.Args[0] == v
	}
	if isBuiltin(c, "delete") {
		return len(c.Args) > 0 && c.Args[0] == v
	}
	// Channel / non-mutating builtins.
	if isBuiltin(c, "close") || isBuiltin(c, "len") || isBuiltin(c, "cap") ||
		isBuiltin(c, "make") || isBuiltin(c, "new") {
		return false
	}

	if eff, ok := stdlibOperandEffect(c, v); ok {
		return eff == effectWrite
	}

	// The interface word is copied. A []byte argument, however,
	// can be modified by the implementation.
	if c.IsInvoke() && c.Value == v {
		return false
	}

	// A pointer-free value or Field/Extract/non-indirect load is a copy;
	// the callee cannot write the caller's cell through it.
	if isValueCopyArg(v) || !mayContainPointers(v.Type()) {
		return false
	}

	callee := c.StaticCallee()
	if callee != nil {
		if isConcurrentSafeValuePass(pass, v) {
			return false
		}
		if isAtomicCallee(callee) {
			// Atomic ops mutate the atomic cell. Count as writes so share/freeze
			// sites must prove atomics-only (or a lock) rather than treating
			// them as read-only no-ops. Freeze still skips them in globalWrites.
			return true
		}
		if sh, ok := lookupStdlibShape(callee); ok {
			hasRecv := callee.Signature.Recv() != nil
			for i, arg := range c.Args {
				if arg != v {
					continue
				}
				return shapeEffectForArg(sh, i, hasRecv) == effectWrite
			}
			return false
		}
		if isStdlibReadOnlyCall(callee) {
			return false
		}
		if isWhitelistedSyncMethod(callee, v) {
			return false
		}
		if isSyncMutexMethod(callee) && receiverIs(c, v) {
			return false
		}
		if isRWMutexMethod(callee) && receiverIs(c, v) {
			return true
		}
		// Any callee with a body: look through (including cross-package when
		// SSA bodies are present).
		if len(callee.Blocks) > 0 {
			return calleeWritesParam(pass, c, v, callee, visiting)
		}
		// Bodyless: consult WritesParams Fact from the defining package.
		if known, writes := writesParamsFact(pass, c, v); known {
			return writes
		}
		// Still unknown: pessimistic. ([]byte/string read-only defaults apply
		// only to interface invokes above — not arbitrary bodyless APIs.)
		if pessimistic && argOrRecvIs(c, v) {
			return true
		}
		return false
	}

	if isConcurrentSafeValuePass(pass, v) {
		return false
	}
	if pessimistic && argOrRecvIs(c, v) {
		return true
	}
	return false
}

func isPayloadType(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if b, ok := t.Underlying().(*types.Basic); ok {
		return b.Kind() == types.String || b.Kind() == types.UntypedString
	}
	if s, ok := t.Underlying().(*types.Slice); ok {
		elem := types.Unalias(s.Elem()).Underlying()
		if b, ok := elem.(*types.Basic); ok {
			return b.Kind() == types.Byte || b.Kind() == types.Uint8
		}
	}
	return false
}

func calleeWritesParam(pass *analysis.Pass, c *ssa.CallCommon, v ssa.Value, callee *ssa.Function, visiting map[*ssa.Function]bool) bool {
	if callee == nil || visiting[callee] {
		return false
	}
	visiting[callee] = true
	for i, arg := range c.Args {
		if arg != v {
			continue
		}
		if i >= len(callee.Params) {
			continue
		}
		if isWrittenInVisiting(pass, callee.Params[i], map[*ssa.Function]bool{callee: true}, true, visiting) {
			return true
		}
	}
	return false
}

func isBuiltin(c *ssa.CallCommon, name string) bool {
	if c.Value == nil {
		return false
	}
	b, ok := c.Value.(*ssa.Builtin)
	return ok && b.Name() == name
}

func argOrRecvIs(c *ssa.CallCommon, v ssa.Value) bool {
	if c.IsInvoke() && c.Value == v {
		return true
	}
	for _, a := range c.Args {
		if a == v {
			return true
		}
	}
	return false
}

func receiverIs(c *ssa.CallCommon, v ssa.Value) bool {
	if len(c.Args) == 0 {
		return false
	}
	return c.Args[0] == v || (c.IsInvoke() && c.Value == v)
}

func isWhitelistedSync(v ssa.Value) bool {
	if isNamedSyncType(v.Type(), "WaitGroup", "Once", "Map") {
		return true
	}
	return isSingleflightGroup(v.Type())
}

func isSingleflightGroup(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := n.Obj()
	return obj != nil && obj.Pkg() != nil &&
		obj.Pkg().Path() == "golang.org/x/sync/singleflight" && obj.Name() == "Group"
}

// isShareSafeStdlib reports values whose stdlib type is designed for safe
// concurrent sharing without a caller-held sync.Mutex (context.Context and
// *net/http.Server's Serve/Shutdown protocol).
func isShareSafeStdlib(v ssa.Value) bool {
	return isConcurrentSafeValue(v)
}

func isContextType(t types.Type) bool {
	t = types.Unalias(t)
	// Closure captures of interfaces are *Context.
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := n.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "context" && obj.Name() == "Context"
}

func isHTTPServerType(t types.Type) bool {
	t = types.Unalias(t)
	// FreeVar of *Server is **Server.
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := n.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "Server"
}

func isMutexLike(v ssa.Value) bool {
	return isNamedSyncType(v.Type(), "Mutex", "RWMutex")
}

func isNamedSyncType(t types.Type, names ...string) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := n.Obj()
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "sync" {
		return false
	}
	for _, name := range names {
		if obj.Name() == name {
			return true
		}
	}
	return false
}

func isWhitelistedSyncMethod(fn *ssa.Function, recv ssa.Value) bool {
	if fn == nil || fn.Signature.Recv() == nil {
		return false
	}
	name := fn.Name()
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	recvMatches := func(typeName string) bool {
		return recv != nil && isNamedSyncType(recv.Type(), typeName)
	}
	switch name {
	case "Add", "Done", "Wait":
		return recvMatches("WaitGroup") || recvTypeIs(fn, "WaitGroup")
	case "Do":
		if recvMatches("Once") || recvTypeIs(fn, "Once") {
			return true
		}
		return (recv != nil && isSingleflightGroup(recv.Type())) || isSingleflightGroup(fn.Signature.Recv().Type())
	case "DoChan", "Forget":
		return (recv != nil && isSingleflightGroup(recv.Type())) || isSingleflightGroup(fn.Signature.Recv().Type())
	case "Load", "Store", "LoadOrStore", "LoadAndDelete", "Delete", "Swap", "CompareAndSwap", "Range", "Clear":
		return recvMatches("Map") || recvTypeIs(fn, "Map")
	}
	return false
}

func recvTypeIs(fn *ssa.Function, name string) bool {
	if fn.Signature.Recv() == nil {
		return false
	}
	return isNamedSyncType(fn.Signature.Recv().Type(), name)
}

func isSyncMutexMethod(fn *ssa.Function) bool {
	if fn == nil || fn.Signature.Recv() == nil {
		return false
	}
	switch fn.Name() {
	case "Lock", "Unlock", "TryLock":
		return isNamedSyncType(fn.Signature.Recv().Type(), "Mutex")
	}
	return false
}

func isRWMutexMethod(fn *ssa.Function) bool {
	if fn == nil || fn.Signature.Recv() == nil {
		return false
	}
	switch fn.Name() {
	case "Lock", "Unlock", "TryLock", "RLock", "RUnlock", "TryRLock":
		return isNamedSyncType(fn.Signature.Recv().Type(), "RWMutex")
	}
	return false
}

func isMutexMethod(fn *ssa.Function) bool {
	return isSyncMutexMethod(fn) || isRWMutexMethod(fn)
}

// ValueOf itself only reads. The resulting Value and its addressable
// projections can still be used to mutate the original object.
func reflectedAlias(call *ssa.Call, set map[ssa.Value]bool) bool {
	c := call.Common()
	if len(c.Args) == 0 || !set[c.Args[0]] {
		return false
	}
	switch stdlibShapeKey(c.StaticCallee()) {
	case "reflect.ValueOf", "(reflect.Value).Elem", "(reflect.Value).Addr",
		"(reflect.Value).Field", "(reflect.Value).FieldByName", "(reflect.Value).FieldByIndex",
		"(reflect.Value).Index", "(reflect.Value).Slice", "(reflect.Value).Slice3",
		"(reflect.Value).Interface", "(reflect.Value).Bytes":
		return true
	}
	return false
}
