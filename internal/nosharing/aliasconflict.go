package nosharing

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// aliasIndex groups values connected by modeled SSA operations that
// can carry references to the same storage. A component includes both
// containers and their contents. Membership can only invalidate a proof.
// Never use it to identify the same lock or to prove two addresses disjoint.
type aliasIndex struct {
	parent map[ssa.Value]ssa.Value

	accesses map[*ssa.Function][]aliasAccess
	calls    map[*ssa.Function][]*ssa.Call
	holds    map[*ssa.Function]map[ssa.Instruction]holdSet
}

type aliasAccess struct {
	instr, site     ssa.Instruction // memory operation and its call site, if projected
	addr, origin    ssa.Value       // original address and corresponding caller argument
	write, indirect bool
}

func (a *aliasIndex) find(v ssa.Value) ssa.Value {
	for a.parent[v] != nil {
		p := a.parent[v]
		if next := a.parent[p]; next != nil {
			a.parent[v] = next
		}
		v = p
	}
	return v
}

func (a *aliasIndex) link(x, y ssa.Value) {
	if x == nil || y == nil || x == y {
		return
	}
	// In particular, two assignments of nil do not connect the variables.
	if _, ok := x.(*ssa.Const); ok {
		return
	}
	if _, ok := y.(*ssa.Const); ok {
		return
	}
	x, y = a.find(x), a.find(y)
	if x != y {
		a.parent[x] = y
	}
}

func (a *aliasIndex) record(i ssa.Instruction, addr ssa.Value, write bool) {
	// Direct field and element accesses already have separate guard and
	// partition checks. Look for an access through a loaded pointer, a
	// type assertion or a returned reference on at least one side.
	fn := i.Parent()
	a.accesses[fn] = append(a.accesses[fn], aliasAccess{
		instr: i, site: i, addr: addr, origin: addr,
		write: write, indirect: indirectBase(addr),
	})
}

func accessBase(addr ssa.Value) ssa.Value {
	base := addr
walk:
	for {
		switch node := base.(type) {
		case *ssa.FieldAddr:
			base = node.X
		case *ssa.IndexAddr:
			if _, ok := node.X.Type().Underlying().(*types.Pointer); !ok {
				break walk
			}
			base = node.X
		default:
			break walk
		}
	}
	return base
}

func indirectBase(addr ssa.Value) bool {
	switch accessBase(addr).(type) {
	case *ssa.Call, *ssa.Lookup, *ssa.Extract, *ssa.TypeAssert, *ssa.UnOp, *ssa.Phi, *ssa.ChangeType, *ssa.Convert:
		return true
	}
	return false
}

func buildAliasIndex(funcs []*ssa.Function) *aliasIndex {
	a := &aliasIndex{
		parent:   map[ssa.Value]ssa.Value{},
		accesses: map[*ssa.Function][]aliasAccess{},
		calls:    map[*ssa.Function][]*ssa.Call{},
		holds:    map[*ssa.Function]map[ssa.Instruction]holdSet{},
	}
	for _, fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, i := range b.Instrs {
				switch v := i.(type) {
				case *ssa.Store:
					a.record(i, v.Addr, true)
					if mayContainPointers(v.Val.Type()) {
						a.link(v.Addr, v.Val)
					}
				case *ssa.UnOp:
					if v.Op == token.MUL {
						a.record(i, v.X, false)
					}
					if mayContainPointers(v.Type()) {
						a.link(v, v.X)
					}
				case *ssa.MakeClosure:
					target := v.Fn.(*ssa.Function)
					for j, x := range v.Bindings {
						a.link(target.FreeVars[j], x)
					}
				case *ssa.MapUpdate:
					if mayContainPointers(v.Value.Type()) {
						a.link(v.Map, v.Value)
					}
				case *ssa.Send:
					if mayContainPointers(v.X.Type()) {
						a.link(v.Chan, v.X)
					}
				case *ssa.Call, *ssa.Go, *ssa.Defer:
					c := callCommonOf(i)
					cal := staticCallee(c)
					// Connect goroutine arguments to their formals, and
					// parameters that can flow through a return value.
					// Project void helpers at the call site below.
					_, launch := i.(*ssa.Go)
					if cal != nil && (launch || cal.Signature.Results().Len() > 0) {
						for j, x := range c.Args {
							if j < len(cal.Params) && mayContainPointers(x.Type()) {
								a.link(x, cal.Params[j])
							}
						}
					}
					call, ok := i.(*ssa.Call)
					if !ok {
						continue
					}
					if cal != nil && len(cal.Blocks) > 0 {
						a.calls[fn] = append(a.calls[fn], call)
					}
					if recv, ok := atomicPtrCall(call, "Load"); ok {
						a.link(call, recv)
					}
					if recv, ok := atomicPtrCall(call, "Store"); ok {
						a.link(recv, c.Args[len(c.Args)-1])
					}
					if !mayContainPointers(call.Type()) || cal != nil && cal.Signature.Results().Len() == 0 {
						continue
					}
					if cal != nil && len(cal.Blocks) > 0 {
						// A function is the common node for its return values.
						a.link(call, cal)
					} else {
						for _, arg := range c.Args {
							if mayContainPointers(arg.Type()) {
								a.link(call, arg)
							}
						}
					}
				case *ssa.Return:
					for _, x := range v.Results {
						if mayContainPointers(x.Type()) {
							a.link(fn, x)
						}
					}
				case *ssa.IndexAddr:
					a.link(v, v.X)
				case *ssa.FieldAddr:
					a.link(v, v.X)
				case *ssa.Slice:
					a.link(v, v.X)
				case *ssa.Lookup:
					a.link(v, v.X)
				case *ssa.TypeAssert:
					a.link(v, v.X)
				case *ssa.Extract:
					a.link(v, v.Tuple)
				case *ssa.MakeInterface:
					a.link(v, v.X)
				case *ssa.ChangeInterface:
					a.link(v, v.X)
				case *ssa.ChangeType:
					a.link(v, v.X)
				case *ssa.Convert:
					a.link(v, v.X)
				case *ssa.Field:
					if mayContainPointers(v.Type()) {
						a.link(v, v.X)
					}
				case *ssa.Index:
					if mayContainPointers(v.Type()) {
						a.link(v, v.X)
					}
				case *ssa.Phi:
					if mayContainPointers(v.Type()) {
						for _, x := range v.Edges {
							a.link(v, x)
						}
					}
				}
			}
		}
	}
	// Project reads and writes in helpers onto the actual argument.
	// In particular, a parameter passed to look(a) and look(b) isn't
	// evidence that the two allocations overlap.
	for fn, calls := range a.calls {
		for _, call := range calls {
			cal := staticCallee(call.Common())
			for _, acc := range a.accesses[cal] {
				if acc.site != acc.instr {
					continue // Already projected at a call site.
				}
				param, ok := accessBase(acc.addr).(*ssa.Parameter)
				if !ok || param.Parent() != cal {
					continue
				}
				for j, p := range cal.Params {
					if p != param || j >= len(call.Common().Args) {
						continue
					}
					arg := call.Common().Args[j]
					acc.site = call
					acc.indirect = indirectBase(arg)
					acc.origin = arg
					a.accesses[fn] = append(a.accesses[fn], acc)
				}
			}
		}
	}
	return a
}

// Compare both sides symmetrically. The parent can be the side that
// reaches the pointee indirectly, and either access can be the write.
func (a *analyzer) aliasConflict(g *ssa.Go, worker map[*ssa.Function]bool) (aliasAccess, aliasAccess, bool) {
	if a.aliases == nil {
		a.aliases = buildAliasIndex(a.funcs)
	}
	idx := a.aliases
	roots := map[ssa.Value]bool{}
	for _, arg := range g.Common().Args {
		roots[idx.find(arg)] = true
	}
	if mc, ok := g.Common().Value.(*ssa.MakeClosure); ok {
		for _, v := range mc.Bindings {
			roots[idx.find(v)] = true
		}
	}
	child := map[ssa.Value][]aliasAccess{}
	for fn := range worker {
		for _, x := range idx.accesses[fn] {
			k := idx.find(x.origin)
			if roots[k] {
				child[k] = append(child[k], x)
			}
		}
	}
	if len(child) == 0 {
		return aliasAccess{}, aliasAccess{}, false
	}
	check := func(fn *ssa.Function, via ssa.Instruction, sibling bool) (aliasAccess, aliasAccess, bool) {
		for _, y := range idx.accesses[fn] {
			for _, x := range child[idx.find(y.origin)] {
				if (!x.indirect && !y.indirect) || (!x.write && !y.write) {
					continue
				}
				anchor := via
				if anchor == nil {
					anchor = y.site
				}
				if !sibling && ((instrBeforeGo(anchor, g) && !blockInCycle(anchor.Block())) || instrAfterJoin(anchor, g.Parent(), g)) {
					continue
				}
				if !types.Identical(pointeeType(x.addr.Type()).Underlying(), pointeeType(y.addr.Type()).Underlying()) || idx.commonLock(g, x, y) {
					continue
				}
				return x, y, true
			}
		}
		return aliasAccess{}, aliasAccess{}, false
	}
	// A call can access the same storage via a parameter in a helper.
	// Retain the parent call site for program order and terminate cycles.
	type frame struct {
		fn  *ssa.Function
		via ssa.Instruction
	}
	walk := func(start *ssa.Function, sibling bool) (aliasAccess, aliasAccess, bool) {
		todo := []frame{{start, nil}}
		seen := map[*ssa.Function]bool{}
		for len(todo) > 0 {
			f := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if f.fn == nil || seen[f.fn] {
				continue
			}
			if !sibling && f.via != nil && ((instrBeforeGo(f.via, g) && !blockInCycle(f.via.Block())) || instrAfterJoin(f.via, g.Parent(), g)) {
				continue
			}
			seen[f.fn] = true
			if x, y, ok := check(f.fn, f.via, sibling); ok {
				return x, y, true
			}
			for _, call := range idx.calls[f.fn] {
				anchor := f.via
				if anchor == nil {
					anchor = call
				}
				todo = append(todo, frame{staticCallee(call.Common()), anchor})
			}
		}
		return aliasAccess{}, aliasAccess{}, false
	}
	if x, y, ok := walk(g.Parent(), false); ok {
		return x, y, true
	}
	for _, block := range g.Parent().Blocks {
		for _, inst := range block.Instrs {
			sibling, ok := inst.(*ssa.Go)
			if !ok || sibling == g {
				continue
			}
			if x, y, ok := walk(staticCallee(sibling.Common()), true); ok {
				return x, y, true
			}
		}
	}
	return aliasAccess{}, aliasAccess{}, false
}

// Compare must-held keys directly. Matching two mutex field names
// or finding their receivers in one alias component is insufficient.
func (idx *aliasIndex) commonLock(g *ssa.Go, x, y aliasAccess) bool {
	held := func(acc aliasAccess) holdSet {
		fn := acc.instr.Parent()
		if idx.holds[fn] == nil {
			idx.holds[fn] = analyzeMustHold(fn)
		}
		return idx.holds[fn][acc.instr]
	}
	for guard, mode := range held(x) {
		if mode != holdWrite || held(y)[guard] != holdWrite {
			continue
		}
		// A receiver parameter may refer to different objects in two
		// calls. For direct inline fields, overlap implies the receiver
		// is the same and thus so is its lock. Never infer this across
		// a pointer load from the receiver.
		if guard.field >= 0 && guard.base == accessBase(x.addr) && guard.base == accessBase(y.addr) {
			if _, ok := guard.base.(*ssa.Parameter); ok {
				return true
			}
		}
		switch base := guard.base.(type) {
		case *ssa.Global:
			return true
		case *ssa.Alloc:
			// A lock allocated separately by each worker does not
			// protect shared storage, even at the same SSA site.
			if base.Parent() == g.Parent() && dominatesInstr(base, g) && !blockInCycle(base.Block()) {
				return true
			}
		}
	}
	return false
}
