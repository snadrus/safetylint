package nosharing

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// collectRoots finds values shared between the spawning goroutine and the
// callee: closure free variables, pointer-ish arguments, and package globals
// accessed from goroutine-reachable code.
func collectRoots(g *ssa.Go, callee *ssa.Function, globals map[*ssa.Global]bool) []sharedRoot {
	var roots []sharedRoot
	seen := map[ssa.Value]bool{}

	add := func(v ssa.Value, reason string) {
		if v == nil || seen[v] {
			return
		}
		seen[v] = true
		roots = append(roots, sharedRoot{val: v, reason: reason})
	}

	// Closure free variables (captures). Prefer the FreeVar inside the
	// callee for write detection; also keep the binding so spawner-side
	// writes after go are visible. Package globals are freeze-owned: do
	// not also treat a FreeVar cell that merely names a global as a
	// separate shared heap root.
	if common := g.Common(); common != nil {
		if mc, ok := common.Value.(*ssa.MakeClosure); ok {
			for i, bind := range mc.Bindings {
				name := "?"
				if i < len(callee.FreeVars) {
					name = callee.FreeVars[i].Name()
				}
				add(bind, "captured free variable "+name)
				if i < len(callee.FreeVars) && !isGlobalObject(bind) {
					add(callee.FreeVars[i], "captured free variable "+name)
				}
			}
		}
	}

	// Arguments at the go call site.
	for i, arg := range g.Common().Args {
		if !mayContainPointers(arg.Type()) && !isAddressTakenLocal(arg) {
			continue
		}
		add(arg, "pointer-ish argument")
		if i < len(callee.Params) {
			add(callee.Params[i], "pointer-ish parameter")
		}
	}

	// Package globals accessed from goroutine-reachable functions.
	reachable := reachableFuncs(callee, callee.Pkg)
	for fn := range reachable {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				for _, op := range instr.Operands(nil) {
					if op == nil || *op == nil {
						continue
					}
					if gl, ok := (*op).(*ssa.Global); ok {
						if len(globals) == 0 || globals[gl] {
							add(gl, "package global accessed from goroutine")
						}
					}
				}
			}
		}
	}

	return roots
}

// sharePeers returns focus plus non-global roots that refer to the same
// shared object identity: same stripToObject, or the same pointer/element
// type (so Alloc/Param/FreeVar views of one value stay together for tied
// mutex and partition proofs without pulling in unrelated aliases).
func sharePeers(focus ssa.Value, roots []sharedRoot) []sharedRoot {
	if focus == nil {
		return nil
	}
	focusObj := stripToObject(focus)
	focusTy := focus.Type().String()
	seen := map[ssa.Value]bool{}
	var out []sharedRoot
	add := func(r sharedRoot) {
		if r.val == nil || seen[r.val] {
			return
		}
		if _, ok := r.val.(*ssa.Global); ok {
			return
		}
		seen[r.val] = true
		out = append(out, r)
	}
	add(sharedRoot{val: focus, reason: "focus"})
	for _, r := range roots {
		if r.val == nil {
			continue
		}
		if r.val == focus || stripToObject(r.val) == focusObj {
			add(r)
			continue
		}
		if r.val.Type().String() == focusTy {
			add(r)
		}
	}
	return out
}

// sameObjectPeersGo returns roots that alias the same cell as focus (Alloc /
// Global / FreeVar / Parameter bindings), excluding unrelated same-type locals.
func sameObjectPeersGo(focus ssa.Value, roots []sharedRoot, spawner *ssa.Function, g *ssa.Go, allFuncs map[*ssa.Function]bool) []sharedRoot {
	if focus == nil {
		return nil
	}
	funcs := allFuncs
	if funcs == nil {
		funcs = map[*ssa.Function]bool{}
		if spawner != nil {
			funcs[spawner] = true
		}
		for _, r := range roots {
			if r.val != nil && r.val.Parent() != nil {
				funcs[r.val.Parent()] = true
			}
		}
	}
	cells := map[ssa.Value]bool{focus: true}
	if obj := stripToObject(focus); obj != nil {
		cells[obj] = true
	}
	callerCount := map[*ssa.Function]int{}
	oneCaller := func(fn *ssa.Function) bool {
		if fn == nil {
			return false
		}
		n, ok := callerCount[fn]
		if !ok {
			n = staticCallerCount(fn, funcs)
			callerCount[fn] = n
		}
		return n == 1
	}
	// Fixpoint: chase Alloc↔Parameter↔FreeVar aliases through call/go sites.
	for changed := true; changed; {
		changed = false
		add := func(v ssa.Value) {
			if v == nil || cells[v] {
				return
			}
			cells[v] = true
			changed = true
		}
		snapshot := make([]ssa.Value, 0, len(cells))
		for c := range cells {
			snapshot = append(snapshot, c)
		}
		for _, c := range snapshot {
			for _, x := range closureBindingCells(spawner, c) {
				add(x)
			}
			for _, x := range goParamBindings(g, c) {
				add(x)
			}
			for _, p := range paramsReceivingCell(c, funcs) {
				add(p)
			}
			// Follow a parameter back to its argument only when that
			// function has one static call site. look(a) and look(b) share
			// a parameter, not an object; spawn(s) with one caller does.
			if oneCaller(parentOf(c)) {
				for _, x := range argsPassedAs(c, funcs) {
					add(x)
					add(stripToObject(x))
				}
			}
			if g != nil {
				for i, arg := range g.Common().Args {
					if arg == c || stripToObject(arg) == c || stripToObject(arg) == stripToObject(c) {
						add(arg)
						add(stripToObject(arg))
						if cal := staticCallee(g.Common()); cal != nil && i < len(cal.Params) {
							add(cal.Params[i])
						}
					}
				}
			}
		}
		for _, r := range roots {
			if r.val == nil {
				continue
			}
			if fv, ok := r.val.(*ssa.FreeVar); ok {
				for _, b := range closureBindingCells(spawner, fv) {
					if cells[b] {
						add(fv)
					}
				}
			}
			if cells[stripToObject(r.val)] {
				add(r.val)
			}
		}
	}
	seen := map[ssa.Value]bool{}
	var out []sharedRoot
	addRoot := func(r sharedRoot) {
		if r.val == nil || seen[r.val] {
			return
		}
		if _, ok := r.val.(*ssa.Global); ok {
			return
		}
		// A distinct heap allocation whose type cannot contain the focus
		// object is a different object: both flowing into one callee
		// parameter (e.g. a watcher-registration func) does not make them
		// alias, so its accesses do not belong in this proof.
		if allocPeerDisjoint(focus, r.val) || distinctAllocPeer(focus, r.val) {
			return
		}
		seen[r.val] = true
		out = append(out, r)
	}
	addRoot(sharedRoot{val: focus, reason: "focus"})
	for _, r := range roots {
		if r.val == nil {
			continue
		}
		if cells[r.val] || cells[stripToObject(r.val)] {
			addRoot(r)
		}
	}
	// Also synthesize peers for aliased Parameters/Allocs not already in roots
	// so their accesses join the mutex proof.
	for c := range cells {
		switch c.(type) {
		case *ssa.Parameter, *ssa.Alloc, *ssa.FreeVar:
			addRoot(sharedRoot{val: c, reason: "alias"})
		}
	}
	return out
}

// distinctAllocPeer reports that focus and peer are two different Alloc
// instructions of the same type. Each Alloc is its own object. A peer whose
// allocated type merely embeds the focus type is left to allocPeerDisjoint,
// which keeps it.
func distinctAllocPeer(focus, peer ssa.Value) bool {
	focusAlloc, ok := stripToObject(focus).(*ssa.Alloc)
	if !ok {
		return false
	}
	peerAlloc, ok := peer.(*ssa.Alloc)
	if !ok || peerAlloc == focusAlloc {
		return false
	}
	fp, ok := focusAlloc.Type().Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	pp, ok := peerAlloc.Type().Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	return types.Identical(fp.Elem(), pp.Elem())
}

// allocPeerDisjoint reports that peer is a distinct heap allocation whose
// allocated type cannot contain (or be) the type of the object focus points
// to. Two different Alloc instructions always create disjoint objects, so
// accesses to such a peer can never touch focus's object.
func allocPeerDisjoint(focus, peer ssa.Value) bool {
	al, ok := peer.(*ssa.Alloc)
	if !ok || al == focus || al == stripToObject(focus) {
		return false
	}
	fp, ok := focus.Type().Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	ap, ok := al.Type().Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	return !typeContainsObject(ap.Elem(), fp.Elem(), map[types.Type]bool{})
}

// typeContainsObject reports whether an object of type hay may contain (or
// be) an object of type needle, considering value embedding only: pointer
// fields reference separate allocations. Interface or type-parameter needles
// are conservatively assumed contained.
func typeContainsObject(hay, needle types.Type, seen map[types.Type]bool) bool {
	if types.Identical(hay, needle) {
		return true
	}
	switch needle.Underlying().(type) {
	case *types.Interface, *types.TypeParam:
		return true
	}
	if seen[hay] {
		return false
	}
	seen[hay] = true
	switch h := hay.Underlying().(type) {
	case *types.Struct:
		for i := 0; i < h.NumFields(); i++ {
			if typeContainsObject(h.Field(i).Type(), needle, seen) {
				return true
			}
		}
	case *types.Array:
		return typeContainsObject(h.Elem(), needle, seen)
	}
	return false
}

// sharedReference reports that v is a reference the callee can retain:
// pointer, slice, map, chan, interface, or function value. Pointer-free
// values and structs passed by value are copies; the callee cannot mutate
// the caller's cell through them. A package-level *ssa.Function captures
// nothing.
func sharedReference(v ssa.Value) bool {
	if v == nil {
		return false
	}
	if _, ok := v.(*ssa.Function); ok {
		return false
	}
	t := v.Type()
	if t == nil || !mayContainPointers(t) {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Interface, *types.Signature:
		return true
	default:
		return false
	}
}

// shareValueAliases returns copies of focus that name the same reference:
// loads from cells focus was stored into, phi/conversion copies, and closure
// free vars bound from it. The cell focus is stored into is not itself an
// alias — writing the pointer into a local does not mutate the object.
// Sibling arguments of a parameter focus flows to are not aliases.
func shareValueAliases(focus ssa.Value, funcs map[*ssa.Function]bool) []sharedRoot {
	if !sharedReference(focus) {
		return nil
	}
	alias := map[ssa.Value]bool{focus: true}
	// The allocation focus points into. A load is not walked: the spill
	// local or pointer-field slot it came from is a different object, and
	// storing a new pointer there does not mutate the one that was shared.
	if obj := shareObject(focus); obj != focus && sharedReference(obj) {
		alias[obj] = true
	}
	holders := map[ssa.Value]bool{}
	for changed := true; changed; {
		changed = false
		add := func(v ssa.Value) {
			if v == nil || alias[v] || !sharedReference(v) || len(alias) >= maxRootAliases {
				return
			}
			alias[v] = true
			changed = true
		}
		for fn := range funcs {
			if fn == nil {
				continue
			}
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					switch in := instr.(type) {
					case *ssa.Store:
						if alias[in.Val] && !holders[in.Addr] {
							holders[in.Addr] = true
							changed = true
						}
					case *ssa.UnOp:
						if in.Op == token.MUL && holders[in.X] {
							add(in)
						}
					case *ssa.Phi:
						for _, e := range in.Edges {
							if alias[e] {
								add(in)
								break
							}
						}
					case *ssa.ChangeType:
						if alias[in.X] {
							add(in)
						}
					case *ssa.Convert:
						if alias[in.X] {
							add(in)
						}
					case *ssa.Slice:
						if alias[in.X] {
							add(in)
						}
					case *ssa.MakeInterface:
						if alias[in.X] {
							add(in)
						}
					case *ssa.TypeAssert:
						if alias[in.X] {
							add(in)
						}
					case *ssa.MakeClosure:
						f, _ := in.Fn.(*ssa.Function)
						if f == nil {
							continue
						}
						for i, bind := range in.Bindings {
							if i >= len(f.FreeVars) {
								continue
							}
							// The binding may be the local cell the reference
							// was stored into (escape of a parameter).
							if reachesAlias(bind, alias) || holders[bind] || holders[stripToObject(bind)] {
								add(f.FreeVars[i])
							}
						}
					case *ssa.Call:
						linkShareParam(in.Common(), alias, add)
					case *ssa.Defer:
						linkShareParam(in.Common(), alias, add)
					case *ssa.Go:
						linkShareParam(in.Common(), alias, add)
					}
				}
			}
		}
	}
	out := make([]sharedRoot, 0, len(alias))
	for v := range alias {
		out = append(out, sharedRoot{val: v, reason: "shared reference"})
	}
	return out
}

// shareObject walks field and index addresses out to the allocation they
// sit in. It stops at a load: the loaded pointer is the shared reference,
// and the cell it was loaded from is only a holder.
func shareObject(v ssa.Value) ssa.Value {
	for v != nil {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		case *ssa.Slice:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		case *ssa.Convert:
			v = x.X
		case *ssa.MakeInterface:
			v = x.X
		case *ssa.ChangeInterface:
			v = x.X
		case *ssa.TypeAssert:
			v = x.X
		default:
			return v
		}
	}
	return v
}

// reachesAlias reports whether v is an alias or is derived from one by
// field/index/slice/load/conversion, so a closure that captures &msg[i]
// still names the shared slice.
func reachesAlias(v ssa.Value, alias map[ssa.Value]bool) bool {
	seen := map[ssa.Value]bool{}
	for v != nil && !seen[v] {
		if alias[v] || alias[stripToObject(v)] {
			return true
		}
		seen[v] = true
		switch x := v.(type) {
		case *ssa.IndexAddr:
			v = x.X
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.Slice:
			v = x.X
		case *ssa.UnOp:
			v = x.X
		case *ssa.Field:
			v = x.X
		case *ssa.Index:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		case *ssa.Convert:
			v = x.X
		default:
			return false
		}
	}
	return false
}

// linkShareParam adds the callee parameter that receives an alias. Other
// arguments of that parameter are not aliases: they are different objects
// the same function happens to be called with.
func linkShareParam(c *ssa.CallCommon, alias map[ssa.Value]bool, add func(ssa.Value)) {
	if c == nil {
		return
	}
	cal := c.StaticCallee()
	if cal == nil || len(cal.Blocks) == 0 {
		return
	}
	for i, arg := range c.Args {
		if i < len(cal.Params) && alias[arg] {
			add(cal.Params[i])
		}
	}
}

// calleeReach returns every function reachable from the share call's static
// callee, including goroutines it starts.
func calleeReach(callInstr ssa.Instruction) map[*ssa.Function]bool {
	var c *ssa.CallCommon
	switch in := callInstr.(type) {
	case *ssa.Call:
		c = in.Common()
	case *ssa.Defer:
		c = in.Common()
	default:
		return nil
	}
	if c == nil || c.StaticCallee() == nil {
		return nil
	}
	cal := c.StaticCallee()
	return reachableFuncs(cal, cal.Pkg)
}

// writesAny reports whether any access writes.
func writesAny(accesses []dataAccess) bool {
	for _, acc := range accesses {
		if acc.write {
			return true
		}
	}
	return false
}

// syncReachableFromCall returns functions the share call invokes
// synchronously (Call and Defer, not Go). Writes there happen-before the
// call returns and do not race the callee's retained reference.
func syncReachableFromCall(callInstr ssa.Instruction) map[*ssa.Function]bool {
	var c *ssa.CallCommon
	switch in := callInstr.(type) {
	case *ssa.Call:
		c = in.Common()
	case *ssa.Defer:
		c = in.Common()
	default:
		return nil
	}
	if c == nil {
		return nil
	}
	out := map[*ssa.Function]bool{}
	var walk func(*ssa.Function)
	walk = func(fn *ssa.Function) {
		if fn == nil || out[fn] {
			return
		}
		out[fn] = true
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var cc *ssa.CallCommon
				switch in := instr.(type) {
				case *ssa.Call:
					cc = in.Common()
				case *ssa.Defer:
					cc = in.Common()
				default:
					continue
				}
				if cc != nil {
					walk(cc.StaticCallee())
				}
			}
		}
	}
	walk(c.StaticCallee())
	return out
}

// paramsReceivingCell finds Parameters of callees in funcs that are passed cell
// at a static Call/Go/Defer site (same heap identity).
func parentOf(v ssa.Value) *ssa.Function {
	switch n := v.(type) {
	case *ssa.Parameter:
		return n.Parent()
	case *ssa.Alloc:
		return n.Parent()
	case *ssa.FreeVar:
		return n.Parent()
	default:
		return nil
	}
}

func staticCallerCount(fn *ssa.Function, funcs map[*ssa.Function]bool) int {
	if fn == nil {
		return 0
	}
	n := 0
	for caller := range funcs {
		if caller == nil {
			continue
		}
		for _, b := range caller.Blocks {
			for _, instr := range b.Instrs {
				c := callCommonOf(instr)
				if c == nil {
					continue
				}
				cal := c.StaticCallee()
				if cal == fn || (cal != nil && cal.Origin() == fn) {
					n++
				}
			}
		}
	}
	return n
}

// argsPassedAs returns the concrete arguments passed to Parameter cell.
// Callers must already know the parameter's function has one static call
// site; otherwise those arguments are different objects.
func argsPassedAs(cell ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	p, ok := cell.(*ssa.Parameter)
	if !ok || p.Parent() == nil {
		return nil
	}
	parent := p.Parent()
	idx := -1
	for i, param := range parent.Params {
		if param == p {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	var out []ssa.Value
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				c := callCommonOf(instr)
				if c == nil {
					continue
				}
				cal := c.StaticCallee()
				if cal != parent && (cal == nil || cal.Origin() != parent) {
					continue
				}
				if idx >= len(c.Args) {
					continue
				}
				out = append(out, c.Args[idx])
			}
		}
	}
	return out
}

func paramsReceivingCell(cell ssa.Value, funcs map[*ssa.Function]bool) []*ssa.Parameter {
	if cell == nil {
		return nil
	}
	seen := map[*ssa.Parameter]bool{}
	var out []*ssa.Parameter
	add := func(p *ssa.Parameter) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var c *ssa.CallCommon
				switch in := instr.(type) {
				case *ssa.Call:
					c = in.Common()
				case *ssa.Defer:
					c = in.Common()
				case *ssa.Go:
					c = in.Common()
				default:
					continue
				}
				cal := c.StaticCallee()
				if cal == nil {
					continue
				}
				for i, arg := range c.Args {
					if stripToObject(arg) != cell || i >= len(cal.Params) {
						continue
					}
					add(cal.Params[i])
				}
			}
		}
	}
	return out
}

// goParamBindings returns Alloc/Global cells passed as the go argument that
// becomes Parameter focus (or focus itself when not a Parameter).
func goParamBindings(g *ssa.Go, focus ssa.Value) []ssa.Value {
	if g == nil || focus == nil {
		return nil
	}
	p, ok := focus.(*ssa.Parameter)
	if !ok || p.Parent() == nil {
		return nil
	}
	cal := staticCallee(g.Common())
	if cal == nil {
		return nil
	}
	parent := p.Parent()
	if cal != parent && (cal.Origin() == nil || cal.Origin() != parent) {
		if cal.Name() != parent.Name() {
			return nil
		}
	}
	idx := -1
	for i, param := range parent.Params {
		if param == p {
			idx = i
			break
		}
	}
	if idx < 0 || idx >= len(g.Common().Args) {
		return nil
	}
	cell := stripToObject(g.Common().Args[idx])
	if cell == nil {
		return nil
	}
	return []ssa.Value{cell}
}

// expandRootAliases grows roots to every same-package SSA name for the same
// shareable objects: allocation sites, parameters that may receive them,
// free vars and their bindings. Needed so a tied-mutex proof sees every
// touchpoint after memory enters a shareable state (not only the go-site
// Param/FreeVar).
//
// Alias growth is capped: beyond maxRootAliases the mutex proof fails closed
// (incomplete alias set) rather than exploding on large packages.
const maxRootAliases = 128

func expandRootAliases(roots []sharedRoot, funcs map[*ssa.Function]bool) []sharedRoot {
	// A parameter reached from inside a function aliases the value passed in
	// only when that function has a single static call site. Two calls
	// (look(a) and look(b)) share a parameter and not an object.
	oneCaller := map[*ssa.Function]bool{}
	callers := map[*ssa.Function]int{}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				c := callCommonOf(instr)
				if c == nil {
					continue
				}
				if cal := c.StaticCallee(); cal != nil {
					callers[cal]++
				}
			}
		}
	}
	for cal, n := range callers {
		oneCaller[cal] = n == 1
	}
	seen := map[ssa.Value]bool{}
	var out []sharedRoot
	capped := false
	add := func(v ssa.Value, reason string) {
		if v == nil || seen[v] || capped {
			return
		}
		if len(out) >= maxRootAliases {
			capped = true
			return
		}
		seen[v] = true
		out = append(out, sharedRoot{val: v, reason: reason})
	}
	for _, r := range roots {
		add(r.val, r.reason)
		add(stripToObject(r.val), r.reason)
	}

	for changed := true; changed && !capped; {
		changed = false
		before := len(seen)
		for fn := range funcs {
			if fn == nil || capped {
				continue
			}
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					var c *ssa.CallCommon
					switch in := instr.(type) {
					case *ssa.Call:
						c = in.Common()
					case *ssa.Defer:
						c = in.Common()
					case *ssa.Go:
						c = in.Common()
					case *ssa.MakeClosure:
						f, _ := in.Fn.(*ssa.Function)
						if f == nil {
							continue
						}
						for i, bind := range in.Bindings {
							if i >= len(f.FreeVars) {
								continue
							}
							fv := f.FreeVars[i]
							// Expand from binding→freevar or freevar→binding so
							// sibling closures capturing the same object share
							// one alias set (needed for partition proofs).
							if !seen[bind] && !seen[stripToObject(bind)] && !seen[fv] {
								continue
							}
							add(fv, "alias of shared capture")
							add(bind, "alias of shared capture")
							add(stripToObject(bind), "alias of shared capture")
						}
						continue
					default:
						continue
					}
					cal := c.StaticCallee()
					if cal == nil || cal.Pkg != fn.Pkg {
						continue
					}
					for i, arg := range c.Args {
						// Do not collapse pointer-field projections to the parent
						// object: o.Cli is not an alias of o for sharing purposes.
						argObj := sameObjectRoot(arg)
						argSeen := seen[arg] || (argObj != nil && seen[argObj])
						var param *ssa.Parameter
						if i < len(cal.Params) {
							param = cal.Params[i]
						}
						// Method receivers / params that are only a package
						// global under another SSA name are freeze-owned.
						// Expanding them here causes shared_mem false positives
						// at unrelated go sites and can merge distinct heap
						// objects with the global through a shared Param.
						// The reverse direction (parameter → every argument
						// ever passed to it) is not an alias: look(a) and
						// look(b) share a parameter, not an object.
						argIsGlobal := isGlobalObject(arg) || (argObj != nil && isGlobalObject(argObj))
						if argSeen {
							if !argIsGlobal {
								if param != nil {
									add(param, "alias of shared argument")
								}
								add(arg, "alias of shared argument")
								if argObj != nil {
									add(argObj, "alias of shared argument")
								}
							}
						}
						if param != nil && seen[param] && oneCaller[cal] && !argIsGlobal {
							add(arg, "alias of shared parameter")
							if argObj != nil {
								add(argObj, "alias of shared parameter")
							}
						}
					}
				}
			}
		}
		if len(seen) != before {
			changed = true
		}
	}
	return out
}

// isGlobalObject reports whether v names a package global (possibly through
// FieldAddr / load / conversion stripping).
func isGlobalObject(v ssa.Value) bool {
	if v == nil {
		return false
	}
	if _, ok := v.(*ssa.Global); ok {
		return true
	}
	if _, ok := stripToObject(v).(*ssa.Global); ok {
		return true
	}
	return false
}

// sameObjectRoot strips conversions/loads that stay within one allocated
// object. It does not walk through pointer/map/slice/chan/interface fields:
// those refer to separately allocated objects.
func sameObjectRoot(v ssa.Value) ssa.Value {
	for v != nil {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			if fieldAddrOfIndirect(x) {
				return nil
			}
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return v
			}
			if fieldAddrOfIndirect(x.X) {
				return nil
			}
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		case *ssa.Convert:
			v = x.X
		case *ssa.Slice:
			v = x.X
		case *ssa.Extract:
			// Multi-return extracts are distinct values (e.g. ctx vs cancel
			// from context.WithCancel); the SSA tuple is not one object.
			return v
		case *ssa.Alloc, *ssa.Parameter, *ssa.FreeVar, *ssa.Global:
			return v
		default:
			return v
		}
	}
	return nil
}

// reachableFuncs returns the set of functions in pkg statically reachable
// from start (including start).
func reachableFuncs(start *ssa.Function, pkg *ssa.Package) map[*ssa.Function]bool {
	seen := map[*ssa.Function]bool{}
	var work []*ssa.Function
	add := func(f *ssa.Function) {
		if f == nil || seen[f] {
			return
		}
		if pkg != nil && f.Pkg != nil && f.Pkg != pkg {
			return
		}
		seen[f] = true
		work = append(work, f)
	}
	add(start)
	for len(work) > 0 {
		f := work[len(work)-1]
		work = work[:len(work)-1]
		for _, b := range f.Blocks {
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Call:
					add(staticCallee(in.Common()))
				case *ssa.Defer:
					add(staticCallee(in.Common()))
				case *ssa.Go:
					add(staticCallee(in.Common()))
				case *ssa.MakeClosure:
					if fn, ok := in.Fn.(*ssa.Function); ok {
						add(fn)
					}
				}
			}
		}
	}
	return seen
}

func mayContainPointers(t types.Type) bool {
	t = types.Unalias(t)
	switch t := t.(type) {
	case *types.Pointer, *types.Map, *types.Chan, *types.Slice, *types.Signature:
		return true
	case *types.Interface:
		return true
	case *types.Array:
		return mayContainPointers(t.Elem())
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			if mayContainPointers(t.Field(i).Type()) {
				return true
			}
		}
		return false
	case *types.Named:
		return mayContainPointers(t.Underlying())
	case *types.TypeParam, *types.Union:
		return true
	case *types.Basic:
		return t.Kind() == types.UnsafePointer
	default:
		return true
	}
}

func isAddressTakenLocal(v ssa.Value) bool {
	_, ok := v.(*ssa.Alloc)
	return ok
}

func isAddressableShared(v ssa.Value) bool {
	switch v.(type) {
	case *ssa.Alloc, *ssa.Global, *ssa.FreeVar:
		return true
	default:
		return false
	}
}
