package nosharing

import (
	"go/token"
	"go/types"
	"sync"

	"golang.org/x/tools/go/ssa"
)

// The single-owner proof (scheduler-loop invariant): accesses are safe when
// they all run inside one owner goroutine — a closure (or method) spawned by
// exactly one go statement that executes at most once per object, referenced
// by nothing else — plus its same-package Call/Defer tree. Accesses outside
// the owner must be provably pre-spawn: in the spawning function before the
// go, or in a caller before every call that reaches the spawning function
// (constructor setup).
//
// Two conditions close aliasing holes:
//   - freshness: the owned object must be a locally allocated cell holding
//     locally allocated pointers. A pointer loaded from a shared map means
//     two dynamic spawns can own the same object (bad_curio_locks).
//   - sibling exclusion: no other goroutine that can reach the same cell
//     may touch the owned fields (two event loops are not one owner).
//
// All package-wide facts (spawn list, reachability, per-sibling touched
// fields) are computed once per package and cached: the proof runs per
// go-site × root × field-group and uncached recomputation is quadratic
// enough to exhaust memory on scheduler-sized packages.

// ownerCache holds per-package spawn structure for the single-owner proof.
type ownerCache struct {
	mu     sync.Mutex
	spawns []spawnSite
	owners map[*ssa.Function]*ssa.Go
	// reach memoizes callReachable per function.
	reach map[*ssa.Function]map[*ssa.Function]bool
	// touched memoizes the field indices a spawned function accesses on a
	// given cell (via bound FreeVars or passed args). -1 means a
	// whole-object or unclassifiable access.
	touched map[fnCell]map[int]bool
}

type spawnSite struct {
	g      *ssa.Go
	target *ssa.Function // nil for dynamic go
	cells  []ssa.Value   // canonical objects bound/passed into the goroutine
}

type fnCell struct {
	fn   *ssa.Function
	cell ssa.Value
}

var ownerCaches sync.Map // *ssa.Package → *ownerCache

func ownerCacheFor(pkg *ssa.Package, funcs map[*ssa.Function]bool) *ownerCache {
	if pkg == nil {
		return nil
	}
	if v, ok := ownerCaches.Load(pkg); ok {
		return v.(*ownerCache)
	}
	c := &ownerCache{
		reach:   map[*ssa.Function]map[*ssa.Function]bool{},
		touched: map[fnCell]map[int]bool{},
	}
	c.build(funcs)
	actual, _ := ownerCaches.LoadOrStore(pkg, c)
	return actual.(*ownerCache)
}

func (c *ownerCache) build(funcs map[*ssa.Function]bool) {
	spawnsByTarget := map[*ssa.Function][]*ssa.Go{}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				g, ok := instr.(*ssa.Go)
				if !ok || g.Common() == nil {
					continue
				}
				site := spawnSite{g: g}
				if mc, isMC := g.Common().Value.(*ssa.MakeClosure); isMC {
					site.target, _ = mc.Fn.(*ssa.Function)
					for _, bind := range mc.Bindings {
						if cell := stripToObject(bind); cell != nil {
							site.cells = append(site.cells, cell)
						}
					}
				} else if cal := staticCallee(g.Common()); cal != nil {
					site.target = cal
				}
				for _, arg := range g.Common().Args {
					if cell := stripToObject(arg); cell != nil && mayContainPointers(arg.Type()) {
						site.cells = append(site.cells, cell)
					}
				}
				c.spawns = append(c.spawns, site)
				if site.target != nil {
					spawnsByTarget[site.target] = append(spawnsByTarget[site.target], g)
				}
			}
		}
	}

	c.owners = map[*ssa.Function]*ssa.Go{}
	for target, gos := range spawnsByTarget {
		if len(gos) != 1 {
			continue
		}
		g := gos[0]
		if g.Block() == nil || blockInCycle(g.Block()) {
			continue
		}
		if mc, ok := g.Common().Value.(*ssa.MakeClosure); ok {
			// The closure must have no other references (no stored copies
			// that could be spawned or called elsewhere).
			if refs := mc.Referrers(); refs != nil {
				only := true
				for _, r := range *refs {
					if r != g {
						only = false
						break
					}
				}
				if !only {
					continue
				}
			}
		} else if calledElsewhere(target, g, funcs) {
			continue
		}
		c.owners[target] = g
	}
}

func (c *ownerCache) reachable(fn *ssa.Function) map[*ssa.Function]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.reach[fn]; ok {
		return r
	}
	r := callReachable(fn)
	c.reach[fn] = r
	return r
}

// fieldsTouchedOn returns the top-level field indices of cell that the
// spawned function fn may access, through FreeVars bound to cell in spawner
// or through a parameter receiving cell. Cached per (fn, cell).
func (c *ownerCache) fieldsTouchedOn(g *ssa.Go, target *ssa.Function, spawner *ssa.Function, cell ssa.Value) map[int]bool {
	key := fnCell{fn: target, cell: cell}
	c.mu.Lock()
	if t, ok := c.touched[key]; ok {
		c.mu.Unlock()
		return t
	}
	c.mu.Unlock()

	out := map[int]bool{}
	reach := c.reachable(target)
	var roots []ssa.Value
	for _, fv := range closureFreeVarsBoundTo(spawner, target, cell) {
		roots = append(roots, fv)
	}
	if g != nil && g.Common() != nil {
		for i, arg := range g.Common().Args {
			if stripToObject(arg) == cell && i < len(target.Params) {
				roots = append(roots, target.Params[i])
			}
		}
	}
	for _, r := range roots {
		for _, acc := range collectDataAccesses(r, reach) {
			if acc.addr != nil && (isChanType(acc.addr.Type()) || isChanType(pointeeType(acc.addr.Type()))) {
				continue // channel fields carry their own synchronization
			}
			out[accessFieldIndex(r, acc)] = true
		}
	}

	c.mu.Lock()
	c.touched[key] = out
	c.mu.Unlock()
	return out
}

// singleOwnerGoroutineOK is the whole-object variant: the owner goroutine is
// the only toucher of every field (siblings must touch no field at all).
func singleOwnerGoroutineOK(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool) bool {
	return singleOwnerFieldOK(root, accesses, funcs, -2)
}

// fieldSingleOwnerOK groups the same-object union of accesses per top-level
// field and accepts when each group is chan-only, atomics-only,
// mutex-consistent, or owned by a single goroutine. It must be called with
// the union across all sibling aliases — per-root access lists hide sibling
// goroutines and would make two loops look like one owner.
func fieldSingleOwnerOK(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool) bool {
	if root == nil || len(accesses) == 0 {
		return false
	}
	if _, isGlobal := root.(*ssa.Global); isGlobal {
		return false
	}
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
	sawOwner := false
	for fi, group := range byField {
		if atomicsOnlyAccesses(group) {
			continue
		}
		if singleOwnerFieldOK(root, group, funcs, fi) {
			sawOwner = true
			continue
		}
		if consistentMutexGuards(group, funcs) || freeStandingMutexGuards(group, funcs, false) || freeStandingMutexGuards(group, funcs, true) {
			continue
		}
		return false
	}
	return sawOwner
}

// singleOwnerFieldOK proves single ownership of root (field >= 0: only that
// top-level field; field == -2: the whole object) over the given accesses.
func singleOwnerFieldOK(root ssa.Value, accesses []dataAccess, funcs map[*ssa.Function]bool, field int) bool {
	if root == nil || len(accesses) == 0 {
		return false
	}
	if _, isGlobal := root.(*ssa.Global); isGlobal {
		return false
	}
	pkg := pkgOfFuncs(funcs)
	if pkg == nil {
		return false
	}
	cache := ownerCacheFor(pkg, funcs)
	if cache == nil || len(cache.owners) == 0 {
		return false
	}
	rootCell := canonicalOwnedCell(root)
	if rootCell == nil {
		if p, ok := stripToObject(root).(*ssa.Parameter); ok {
			if al := soleCallerAlloc(p, funcs); al != nil {
				rootCell = al
			}
		}
	}
	if rootCell == nil {
		return false
	}
	// The spawning function returns this object and the goroutine writes
	// an exported field. Other packages can touch that field. Unexported
	// fields stay inside this package, which the owner scan already
	// covers. Mutex and atomic proofs are separate.
	if allocReturned(rootCell) && writesExportedField(accesses) {
		return false
	}
	for closure, g := range cache.owners {
		spawnFn := g.Parent()
		if spawnFn == nil {
			continue
		}
		if !ownedObjectFresh(root, rootCell, funcs) {
			continue
		}
		if siblingTouchesField(cache, g, rootCell, field) {
			continue
		}
		reach := cache.reachable(closure)
		sawOwner := false
		valid := true
		outsideMemo := map[*ssa.Function]bool{}
		for _, acc := range accesses {
			fn := acc.instr.Parent()
			if fn == nil {
				valid = false
				break
			}
			if fn == closure || reach[fn] {
				// The owner's own function is already exclusive
				// (calledElsewhere). A helper in its call tree is not,
				// when some caller outside that tree also runs it:
				// go b.bump(); b.bumpLocked() executes the helper's
				// store on both sides.
				if fn != closure && runsOutsideOwner(fn, closure, reach, g, funcs, outsideMemo, map[*ssa.Function]bool{}) {
					valid = false
					break
				}
				sawOwner = true
				continue
			}
			anchor := acc.instr
			if anchor.Parent() != spawnFn && acc.via != nil && acc.via.Parent() == spawnFn {
				anchor = acc.via
			}
			if anchor.Parent() == spawnFn && instrBeforeInstr(anchor, g) {
				continue
			}
			if callerPreSpawn(acc.instr, acc.via, spawnFn) {
				continue
			}
			valid = false
			break
		}
		if valid && sawOwner && !spawnRepeats(g, rootCell, funcs) {
			return true
		}
	}
	return false
}

// siblingTouchesField reports that a goroutine other than ownerGo may access
// the given field of cell (field == -2: any field). Dynamic spawns refuse.
func siblingTouchesField(cache *ownerCache, ownerGo *ssa.Go, cell ssa.Value, field int) bool {
	for _, site := range cache.spawns {
		if site.g == ownerGo {
			continue
		}
		bound := false
		for _, c := range site.cells {
			if c == cell {
				bound = true
				break
			}
		}
		if !bound {
			continue
		}
		if site.target == nil {
			return true // dynamic go touching the cell: unknown body
		}
		touched := cache.fieldsTouchedOn(site.g, site.target, site.g.Parent(), cell)
		if len(touched) == 0 {
			continue
		}
		if field == -2 || touched[field] || touched[-1] {
			return true
		}
	}
	return false
}

// allocReturned reports that the spawning function returns this alloc
// (or a value derived from it).
func allocReturned(cell ssa.Value) bool {
	al, ok := cell.(*ssa.Alloc)
	if !ok || al == nil || al.Parent() == nil {
		return false
	}
	fn := al.Parent()
	derived := deriveAddrs(al, map[*ssa.Function]bool{fn: true})
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			for _, r := range ret.Results {
				if r == al || derived[r] || stripToObject(r) == al || loadOfStoredAlloc(r, al, derived) {
					return true
				}
			}
		}
	}
	return false
}

// loadOfStoredAlloc reports *cell where cell's store is al. SSA spills a
// local `b := &Box{}` and returns the load of that spill.
func loadOfStoredAlloc(r, al ssa.Value, derived map[ssa.Value]bool) bool {
	u, ok := r.(*ssa.UnOp)
	if !ok || u.Op != token.MUL || u.X == nil || u.X.Referrers() == nil {
		return false
	}
	for _, ref := range *u.X.Referrers() {
		st, ok := ref.(*ssa.Store)
		if !ok || st.Addr != u.X || st.Val == nil {
			continue
		}
		if st.Val == al || derived[st.Val] || stripToObject(st.Val) == al {
			return true
		}
	}
	return false
}

// writesExportedField reports a write of an exported struct field.
// External packages can name that field on a returned pointer.
func writesExportedField(accesses []dataAccess) bool {
	for _, acc := range accesses {
		if !acc.write {
			continue
		}
		fa := fieldAddrOf(acc.addr)
		if fa == nil {
			if st, ok := acc.instr.(*ssa.Store); ok {
				fa = fieldAddrOf(st.Addr)
			}
		}
		if fa == nil {
			continue
		}
		st, ok := underlyingStruct(fa.X.Type())
		if !ok || fa.Field < 0 || fa.Field >= st.NumFields() {
			return true
		}
		if st.Field(fa.Field).Exported() {
			return true
		}
	}
	return false
}

// escapeEntryFuncs is every function another package can call with the
// escaped object: an exported function or method, and a function stored
// in an exported func variable.
func escapeEntryFuncs(funcs map[*ssa.Function]bool, al *ssa.Alloc) []*ssa.Function {
	var out []*ssa.Function
	seen := map[*ssa.Function]bool{}
	var pkg *ssa.Package
	add := func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		if al != nil && al.Parent() != nil && fn.Pkg != nil && fn.Pkg != al.Parent().Pkg {
			return
		}
		seen[fn] = true
		out = append(out, fn)
	}
	for fn := range funcs {
		if fn == nil || fn.Object() == nil || !fn.Object().Exported() {
			continue
		}
		add(fn)
		if pkg == nil {
			pkg = fn.Pkg
		}
	}
	if pkg == nil && al != nil && al.Parent() != nil {
		pkg = al.Parent().Pkg
	}
	if pkg == nil {
		return out
	}
	for fn := range funcs {
		if fn == nil || fn.Pkg != pkg {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok {
					continue
				}
				g, ok := stripToObject(st.Addr).(*ssa.Global)
				if !ok || g.Object() == nil || !g.Object().Exported() {
					continue
				}
				add(funcFromValue(st.Val))
			}
		}
	}
	if pkg.Prog != nil {
		for _, mem := range pkg.Members {
			typ, ok := mem.(*ssa.Type)
			if !ok {
				continue
			}
			for _, recv := range []types.Type{typ.Type(), types.NewPointer(typ.Type())} {
				set := types.NewMethodSet(recv)
				for i := 0; i < set.Len(); i++ {
					sel := set.At(i)
					if sel.Obj() == nil || !sel.Obj().Exported() {
						continue
					}
					add(pkg.Prog.MethodValue(sel))
				}
			}
		}
	}
	return out
}

func funcFromValue(v ssa.Value) *ssa.Function {
	switch x := v.(type) {
	case *ssa.Function:
		return x
	case *ssa.MakeClosure:
		fn, _ := x.Fn.(*ssa.Function)
		return fn
	default:
		return nil
	}
}

// appendConflictingEscapes adds accesses from exported functions that
// another package can call on root, when root leaves this package and
// those functions touch a location this goroutine also writes or reads.
// The package may never call the function. The pointer is still reachable,
// so the call can race with the goroutine.
func appendConflictingEscapes(root ssa.Value, accesses []dataAccess, funcs, goro map[*ssa.Function]bool) []dataAccess {
	al := escapeAlloc(root, funcs)
	if al == nil || !allocEscapesPackage(al, funcs) {
		return accesses
	}
	var goroAcc []dataAccess
	for _, acc := range accesses {
		fn := acc.instr.Parent()
		if fn != nil && goro[fn] {
			goroAcc = append(goroAcc, acc)
		}
	}
	if len(goroAcc) == 0 {
		return accesses
	}
	seen := map[ssa.Instruction]bool{}
	for _, acc := range accesses {
		seen[acc.instr] = true
	}
	for _, fn := range escapeEntryFuncs(funcs, al) {
		var params []*ssa.Parameter
		for _, p := range exportedRecvParams(fn) {
			match, _ := receiverMatchesAlloc(p, al)
			if !match {
				continue
			}
			params = append(params, p)
		}
		for _, p := range params {
			deep := collectDataAccessesDeep(p, reachableFuncs(fn, fn.Pkg), map[ssa.Value]bool{})
			for _, acc := range deep {
				if acc.instr == nil || seen[acc.instr] {
					continue
				}
				if goro[acc.instr.Parent()] {
					continue
				}
				if acc.addr != nil && (isChanType(acc.addr.Type()) || isChanType(pointeeType(acc.addr.Type()))) {
					continue
				}
				if !accessConflicts(root, acc, goroAcc) {
					continue
				}
				seen[acc.instr] = true
				accesses = append(accesses, acc)
			}
		}
	}
	return accesses
}

// allocStoredThrough returns the single Alloc stored into a **T spill.
func allocStoredThrough(al *ssa.Alloc) *ssa.Alloc {
	if al == nil || al.Referrers() == nil {
		return nil
	}
	t := types.Unalias(al.Type())
	p, ok := t.(*types.Pointer)
	if !ok {
		return nil
	}
	if _, ok := types.Unalias(p.Elem()).(*types.Pointer); !ok {
		return nil
	}
	var found *ssa.Alloc
	for _, ref := range *al.Referrers() {
		st, ok := ref.(*ssa.Store)
		if !ok || st.Addr != al || st.Val == nil {
			continue
		}
		inner, ok := stripToObject(st.Val).(*ssa.Alloc)
		if !ok {
			return nil
		}
		if found != nil && found != inner {
			return nil
		}
		found = inner
	}
	return found
}

func escapeAlloc(root ssa.Value, funcs map[*ssa.Function]bool) *ssa.Alloc {
	if al, ok := canonicalOwnedCell(root).(*ssa.Alloc); ok && al != nil {
		// A closure spill is **T. The object another package can call
		// methods on is the alloc stored into that spill.
		if inner := allocStoredThrough(al); inner != nil {
			return inner
		}
		return al
	}
	if p, ok := stripToObject(root).(*ssa.Parameter); ok {
		return soleCallerAlloc(p, funcs)
	}
	return nil
}

// allocEscapesPackage reports that code outside this package can obtain
// the pointer: an exported function returns it, possibly through a chain
// of wrappers, or it is stored in a global an exported function hands out.
func allocEscapesPackage(al *ssa.Alloc, funcs map[*ssa.Function]bool) bool {
	if al == nil || al.Parent() == nil {
		return false
	}
	if exportedResultReaches(al, funcs) {
		return true
	}
	if storedInExportedGlobal(al) {
		return true
	}
	return unexportedGlobalReturned(al, funcs)
}

// exportedResultReaches reports an exported function that returns al, or
// returns the result of a function that does, through any number of wrappers.
func exportedResultReaches(al *ssa.Alloc, funcs map[*ssa.Function]bool) bool {
	if al == nil || al.Parent() == nil || !allocReturned(al) {
		return false
	}
	queue := []*ssa.Function{al.Parent()}
	seen := map[*ssa.Function]bool{al.Parent(): true}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if fn != nil && fn.Object() != nil && fn.Object().Exported() {
			return true
		}
		for caller := range funcs {
			if caller == nil || seen[caller] {
				continue
			}
			if returnsStaticCall(caller, fn) {
				seen[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return false
}

func returnsStaticCall(caller, callee *ssa.Function) bool {
	if caller == nil || callee == nil {
		return false
	}
	for _, b := range caller.Blocks {
		for _, instr := range b.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			for _, r := range ret.Results {
				call, ok := r.(*ssa.Call)
				if !ok || call.Common() == nil {
					continue
				}
				cal := call.Common().StaticCallee()
				if cal == callee || (cal != nil && cal.Origin() == callee) {
					return true
				}
			}
		}
	}
	return false
}

// unexportedGlobalReturned reports a store of al into a global that an
// exported function returns. init may publish the pointer before it starts
// the goroutine; Get still hands the pointer to other packages.
func unexportedGlobalReturned(al *ssa.Alloc, funcs map[*ssa.Function]bool) bool {
	globs := globalsHolding(al, funcs)
	if len(globs) == 0 {
		return false
	}
	for fn := range funcs {
		if fn == nil || fn.Object() == nil || !fn.Object().Exported() {
			continue
		}
		if returnsGlobal(fn, globs) {
			return true
		}
	}
	return false
}

func globalsHolding(al *ssa.Alloc, funcs map[*ssa.Function]bool) map[*ssa.Global]bool {
	out := map[*ssa.Global]bool{}
	if al == nil {
		return out
	}
	derived := deriveAddrs(al, funcs)
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok || st.Val == nil {
					continue
				}
				if st.Val != al && !derived[st.Val] && stripToObject(st.Val) != al {
					continue
				}
				gl, ok := stripToObject(st.Addr).(*ssa.Global)
				if ok {
					out[gl] = true
				}
			}
		}
	}
	return out
}

func returnsGlobal(fn *ssa.Function, globs map[*ssa.Global]bool) bool {
	if fn == nil {
		return false
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			for _, r := range ret.Results {
				if gl, ok := stripToObject(r).(*ssa.Global); ok && globs[gl] {
					return true
				}
				load, ok := r.(*ssa.UnOp)
				if ok && load.Op == token.MUL {
					if gl, ok := load.X.(*ssa.Global); ok && globs[gl] {
						return true
					}
				}
			}
		}
	}
	return false
}

func storedInExportedGlobal(al *ssa.Alloc) bool {
	if al == nil || al.Parent() == nil {
		return false
	}
	derived := deriveAddrs(al, map[*ssa.Function]bool{al.Parent(): true})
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
			gl, ok := stripToObject(st.Addr).(*ssa.Global)
			if !ok || gl.Object() == nil || !gl.Object().Exported() {
				continue
			}
			return true
		}
	}
	return false
}

func valueReturned(fn *ssa.Function, v ssa.Value) bool {
	if fn == nil || v == nil {
		return false
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			for _, r := range ret.Results {
				if r == v || stripToObject(r) == v {
					return true
				}
			}
		}
	}
	return false
}

func exportedRecvParams(fn *ssa.Function) []*ssa.Parameter {
	if fn == nil || fn.Signature == nil {
		return nil
	}
	if fn.Signature.Recv() != nil {
		if len(fn.Params) == 0 {
			return nil
		}
		return fn.Params[:1]
	}
	return fn.Params
}

// receiverMatchesAlloc reports that p is the pointer this alloc publishes,
// or a value receiver of that pointer's element. A value-receiver call
// copies the struct, so a field read in the method is a read of the
// shared object. valueRecv distinguishes that signature.
func receiverMatchesAlloc(p *ssa.Parameter, al *ssa.Alloc) (match, valueRecv bool) {
	if p == nil || al == nil {
		return false, false
	}
	if types.Identical(p.Type(), al.Type()) {
		return true, false
	}
	ptr, ok := al.Type().Underlying().(*types.Pointer)
	if !ok {
		return false, false
	}
	if types.Identical(p.Type(), ptr.Elem()) {
		return true, true
	}
	return false, false
}

func accessConflicts(root ssa.Value, api dataAccess, goro []dataAccess) bool {
	af := accessFieldIndex(root, api)
	for _, gacc := range goro {
		if !api.write && !gacc.write {
			continue
		}
		gf := accessFieldIndex(root, gacc)
		if af >= 0 && gf >= 0 && af != gf {
			continue
		}
		return true
	}
	return false
}

func goReachable(g *ssa.Go) map[*ssa.Function]bool {
	if g == nil || g.Common() == nil {
		return nil
	}
	c := g.Common()
	var cal *ssa.Function
	if !c.IsInvoke() {
		if mc, ok := c.Value.(*ssa.MakeClosure); ok {
			cal, _ = mc.Fn.(*ssa.Function)
		} else {
			cal = c.StaticCallee()
		}
	}
	if cal == nil {
		return nil
	}
	return reachableFuncs(cal, cal.Pkg)
}

// canonicalOwnedCell resolves root to its Alloc cell (FreeVars via their
// unique closure binding).
func canonicalOwnedCell(root ssa.Value) ssa.Value {
	cell := stripToObject(root)
	if fv, ok := cell.(*ssa.FreeVar); ok {
		enclosing := fv.Parent()
		if enclosing == nil {
			return nil
		}
		outer := enclosing.Parent()
		if outer == nil {
			return nil
		}
		cells := closureBindingCells(outer, fv)
		if len(cells) != 1 {
			return nil
		}
		cell = cells[0]
	}
	if _, ok := cell.(*ssa.Alloc); !ok {
		return nil
	}
	return cell
}

// ownedObjectFresh reports that the canonical cell is an Alloc, and if it is
// a pointer cell every value stored into it is itself a local Alloc
// (constructor literal), never a pointer loaded from shared state.
func ownedObjectFresh(root ssa.Value, cell ssa.Value, funcs map[*ssa.Function]bool) bool {
	al, ok := cell.(*ssa.Alloc)
	if !ok {
		return false
	}
	t := types.Unalias(al.Type())
	p, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	if _, isPtrCell := types.Unalias(p.Elem()).(*types.Pointer); !isPtrCell {
		// Alloc of the object itself: fresh by construction.
		return true
	}
	fn := al.Parent()
	if fn == nil {
		return false
	}
	found := false
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			st, ok := instr.(*ssa.Store)
			if !ok || st.Addr != al {
				continue
			}
			if _, isAlloc := stripToObject(st.Val).(*ssa.Alloc); isAlloc {
				found = true
				continue
			}
			// Closure capture of a method receiver. Fresh when every
			// caller passes one local alloc (New's engine).
			if param, ok := st.Val.(*ssa.Parameter); ok && soleCallerAlloc(param, funcs) != nil {
				found = true
				continue
			}
			return false
		}
	}
	return found
}

// soleCallerAlloc reports the single local Alloc passed to p at every
// static call of p's function. A pointer loaded from a map or global is
// not that alloc, so the object is not known to be fresh.
func soleCallerAlloc(p *ssa.Parameter, funcs map[*ssa.Function]bool) *ssa.Alloc {
	if p == nil || p.Parent() == nil {
		return nil
	}
	fn := p.Parent()
	idx := -1
	for i, param := range fn.Params {
		if param == p {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	var found *ssa.Alloc
	n := 0
	for caller := range funcs {
		if caller == nil {
			continue
		}
		for _, b := range caller.Blocks {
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
				if cal == nil || (cal != fn && cal.Origin() != fn) {
					continue
				}
				if idx >= len(c.Args) {
					return nil
				}
				al, ok := stripToObject(c.Args[idx]).(*ssa.Alloc)
				if !ok || (found != nil && al != found) {
					return nil
				}
				found = al
				n++
			}
		}
	}
	if n == 0 {
		return nil
	}
	return found
}

// spawnRepeats reports that this go can run twice on the same cell.
// New allocates the cell, so each call owns a fresh object. Start on an
// existing object does not: two calls, or one call in a loop, start two
// goroutines. sync.Once on the object still runs the body once.
func spawnRepeats(g *ssa.Go, cell ssa.Value, funcs map[*ssa.Function]bool) bool {
	if g == nil || goUnderObjectOnce(g) {
		return false
	}
	hosts := []*ssa.Function{g.Parent()}
	if g.Parent() != nil && g.Parent().Parent() != nil {
		hosts = append(hosts, g.Parent().Parent())
	}
	for _, host := range hosts {
		if host == nil || allocCreatedIn(cell, host) {
			continue
		}
		if callsRepeat(host, funcs) {
			return true
		}
	}
	return false
}

func allocCreatedIn(cell ssa.Value, fn *ssa.Function) bool {
	al, ok := cell.(*ssa.Alloc)
	if !ok || al == nil || fn == nil || al.Parent() != fn {
		return false
	}
	// A **T spill in this function holds a pointer the caller passed.
	// Calling the function again starts another goroutine on that object.
	t := types.Unalias(al.Type())
	p, ok := t.(*types.Pointer)
	if !ok {
		return true
	}
	if _, isPtr := types.Unalias(p.Elem()).(*types.Pointer); isPtr {
		return false
	}
	return true
}

func goUnderObjectOnce(g *ssa.Go) bool {
	if g == nil {
		return false
	}
	if onceDoCallback(g.Parent()) {
		return true
	}
	return onceWrapsGo(g.Parent(), g)
}

// callsRepeat reports two calls of fn, or one call in a loop. A closure is
// not a repeat by itself; its enclosing function is.
func callsRepeat(fn *ssa.Function, funcs map[*ssa.Function]bool) bool {
	if fn == nil || fn.Parent() != nil {
		return false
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
				if cal != fn && (cal == nil || cal.Origin() != fn) {
					continue
				}
				if _, isGo := instr.(*ssa.Go); isGo {
					continue
				}
				n++
				if blockInCycle(b) {
					return true
				}
			}
		}
	}
	return n >= 2
}

func pkgOfFuncs(funcs map[*ssa.Function]bool) *ssa.Package {
	for fn := range funcs {
		if fn != nil && fn.Pkg != nil {
			return fn.Pkg
		}
	}
	return nil
}

// runsOutsideOwner reports that fn, a helper of closure, also runs on a
// call path that is not the owner goroutine. Callers inside the owner tree
// count only when they themselves run outside it. A call that happens-before
// the go has already returned.
func runsOutsideOwner(fn, closure *ssa.Function, reach map[*ssa.Function]bool, g *ssa.Go, funcs map[*ssa.Function]bool, memo, visiting map[*ssa.Function]bool) bool {
	if fn == nil || fn == closure {
		return false
	}
	if v, ok := memo[fn]; ok {
		return v
	}
	if visiting[fn] {
		return false
	}
	visiting[fn] = true
	outside := false
	sites := 0
	for caller := range funcs {
		if caller == nil {
			continue
		}
		for _, b := range caller.Blocks {
			for _, instr := range b.Instrs {
				c := callCommonOf(instr)
				if c == nil || c.StaticCallee() != fn {
					continue
				}
				sites++
				if caller == closure || reach[caller] {
					if runsOutsideOwner(caller, closure, reach, g, funcs, memo, visiting) {
						outside = true
					}
					continue
				}
				if g != nil && g.Parent() == caller && instrBeforeInstr(instr, g) {
					continue
				}
				if g != nil && callerPreSpawn(instr, nil, g.Parent()) {
					continue
				}
				outside = true
			}
		}
	}
	if sites == 0 {
		outside = true
	}
	delete(visiting, fn)
	memo[fn] = outside
	return outside
}

// calledElsewhere reports any call/defer/other-go of target besides g.
func calledElsewhere(target *ssa.Function, g *ssa.Go, funcs map[*ssa.Function]bool) bool {
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if instr == g {
					continue
				}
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
				if staticCallee(c) == target {
					return true
				}
			}
		}
	}
	return false
}
