package nosharing

import (
	"go/build"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

var stdlibPathCache sync.Map

// Helpers brought from main's nosharing proofs (range partition, spawn-scoped
// aliases, stdlib/harmony classification) so those proofs compile against
// this branch's analyzer.
func typeIsSliceOrArray(t types.Type) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	switch t.(type) {
	case *types.Slice, *types.Array:
		return true
	}
	return false
}

type indexRange struct{ lo, hi int64 }

func rangePartitionOK(root ssa.Value, accesses []dataAccess) bool {
	if root == nil || len(accesses) == 0 {
		return false
	}
	if !isSliceOrArrayRoot(root) {
		ok := false
		for _, acc := range accesses {
			if isSliceOrArrayRoot(stripToObject(acc.addr)) || isSliceOrArrayRoot(acc.addr) {
				ok = true
				break
			}
			if sl := sliceOfAccess(acc); sl != nil {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	rangeFns := map[*ssa.Function]bool{}
	for _, acc := range accesses {
		if _, ok := writeRangeOf(acc); ok {
			if fn := acc.instr.Parent(); fn != nil {
				rangeFns[fn] = true
			}
		}
	}
	byFn := map[*ssa.Function][]indexRange{}
	saw := false
	for _, acc := range accesses {
		if isSliceHeaderLoad(acc) {
			continue
		}
		if isSliceHeaderStore(acc) {
			fn := acc.instr.Parent()
			if fn != nil && !rangeFns[fn] {
				continue
			}
			return false
		}
		if !acc.write {
			return false
		}
		r, ok := writeRangeOf(acc)
		if !ok {
			return false
		}
		fn := acc.instr.Parent()
		if fn == nil {
			return false
		}
		byFn[fn] = append(byFn[fn], r)
		saw = true
	}
	// One function's range is not a partition: the sibling goroutine's
	// write may be absent from this access list. Require two owners.
	if !saw || len(byFn) < 2 {
		return false
	}
	merged := map[*ssa.Function]indexRange{}
	for fn, rs := range byFn {
		m, ok := mergeRanges(rs)
		if !ok {
			return false
		}
		merged[fn] = m
	}
	fns := make([]*ssa.Function, 0, len(merged))
	for fn := range merged {
		fns = append(fns, fn)
	}
	for i := 0; i < len(fns); i++ {
		for j := i + 1; j < len(fns); j++ {
			if rangesOverlap(merged[fns[i]], merged[fns[j]]) {
				return false
			}
		}
	}
	return true
}

func writeRangeOf(acc dataAccess) (indexRange, bool) {
	// A write through dst[lo:hi] owns the whole [lo,hi), not just the
	// element actually stored (overlapping slices are a race).
	if sl := sliceOfAccess(acc); sl != nil {
		return constSliceBounds(sl)
	}
	if idx, ok := constIndexStore(acc); ok {
		return indexRange{idx, idx + 1}, true
	}
	return indexRange{}, false
}

func sliceOfAccess(acc dataAccess) *ssa.Slice {
	if sl, ok := acc.addr.(*ssa.Slice); ok {
		return sl
	}
	if sl := peelPadCopyDest(acc); sl != nil {
		return sl
	}
	cur := acc.addr
	if st, ok := acc.instr.(*ssa.Store); ok {
		cur = st.Addr
	}
	for cur != nil {
		switch v := cur.(type) {
		case *ssa.Slice:
			return v
		case *ssa.IndexAddr:
			if sl, ok := v.X.(*ssa.Slice); ok {
				return sl
			}
			if sl := sliceDef(v.X); sl != nil {
				return sl
			}
			cur = v.X
		case *ssa.UnOp:
			if v.Op == token.MUL {
				cur = v.X
				continue
			}
			return nil
		default:
			return sliceDef(cur)
		}
	}
	return nil
}

func peelPadCopyDest(acc dataAccess) *ssa.Slice {
	if sl, ok := acc.addr.(*ssa.Slice); ok {
		return sl
	}
	var c *ssa.CallCommon
	switch in := acc.instr.(type) {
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
	cal := c.StaticCallee()
	if cal != nil && isSrcFirstSliceCopy(cal) {
		first := firstSliceArgIndex(c)
		for i, arg := range c.Args {
			if i == first || arg == nil {
				continue
			}
			if sl := sliceOfValue(arg); sl != nil {
				return sl
			}
		}
	}
	if !c.IsInvoke() {
		if b, ok := c.Value.(*ssa.Builtin); ok && b.Name() == "copy" && len(c.Args) >= 1 {
			if sl := sliceOfValue(c.Args[0]); sl != nil {
				return sl
			}
		}
	}
	return sliceOfValue(acc.addr)
}

func sliceOfValue(v ssa.Value) *ssa.Slice {
	if sl, ok := v.(*ssa.Slice); ok {
		return sl
	}
	return sliceDef(v)
}

func sliceDef(v ssa.Value) *ssa.Slice {
	if sl, ok := v.(*ssa.Slice); ok {
		return sl
	}
	if u, ok := v.(*ssa.UnOp); ok && u.Op == token.MUL {
		if sl := sliceDef(u.X); sl != nil {
			return sl
		}
		return uniqueSliceStore(u.X)
	}
	return uniqueSliceStore(v)
}

func uniqueSliceStore(addr ssa.Value) *ssa.Slice {
	cell := stripToObject(addr)
	if cell == nil {
		return nil
	}
	refs := cell.Referrers()
	if refs == nil {
		return nil
	}
	var found *ssa.Slice
	for _, ref := range *refs {
		st, ok := ref.(*ssa.Store)
		if !ok || stripToObject(st.Addr) != cell {
			continue
		}
		sl, ok := st.Val.(*ssa.Slice)
		if !ok {
			return nil
		}
		if found != nil && found != sl {
			return nil
		}
		found = sl
	}
	return found
}

func constSliceBounds(sl *ssa.Slice) (indexRange, bool) {
	if sl == nil {
		return indexRange{}, false
	}
	lo, ok := constIntOrZero(sl.Low)
	if !ok {
		return indexRange{}, false
	}
	if sl.High == nil {
		return indexRange{}, false
	}
	hi, ok := constIntVal(sl.High)
	if !ok || hi <= lo {
		return indexRange{}, false
	}
	return indexRange{lo, hi}, true
}

func constIntOrZero(v ssa.Value) (int64, bool) {
	if v == nil {
		return 0, true
	}
	return constIntVal(v)
}

func constIntVal(v ssa.Value) (int64, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil {
		return 0, false
	}
	return constant.Int64Val(c.Value)
}

func mergeRanges(rs []indexRange) (indexRange, bool) {
	if len(rs) == 0 {
		return indexRange{}, false
	}
	m := rs[0]
	for _, r := range rs[1:] {
		if r.lo < m.lo {
			m.lo = r.lo
		}
		if r.hi > m.hi {
			m.hi = r.hi
		}
	}
	// Reject holes that would hide an overlap with a sibling's interior.
	covered := make([]bool, int(m.hi-m.lo))
	for _, r := range rs {
		for i := r.lo; i < r.hi; i++ {
			if i < m.lo || i >= m.hi {
				return indexRange{}, false
			}
			covered[i-m.lo] = true
		}
	}
	for _, ok := range covered {
		if !ok {
			return indexRange{}, false
		}
	}
	return m, true
}

func rangesOverlap(a, b indexRange) bool {
	return a.lo < b.hi && b.lo < a.hi
}

func calleeBaseName(fn *ssa.Function) string {
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.IndexByte(name, '['); i >= 0 {
		name = name[:i]
	}
	return name
}

func calleeInGOROOT(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	if orig := fn.Origin(); orig != nil {
		fn = orig
	}
	if path := calleePkgPath(fn); path != "" && stdlibPkgPath(path) {
		return true
	}
	return fileInGOROOT(funcFilename(fn))
}

func stdlibPkgPath(path string) bool {
	if path == "" || strings.Contains(path, ".") {
		return false
	}
	if v, ok := stdlibPathCache.Load(path); ok {
		return v.(bool)
	}
	goroot := build.Default.GOROOT
	ok := false
	if goroot != "" {
		_, err := os.Stat(filepath.Join(goroot, "src", filepath.FromSlash(path)))
		ok = err == nil
	}
	stdlibPathCache.Store(path, ok)
	return ok
}

func fileInGOROOT(file string) bool {
	if file == "" {
		return false
	}
	goroot := build.Default.GOROOT
	if goroot != "" && strings.HasPrefix(file, goroot) {
		return true
	}
	return strings.Contains(file, "/go/src/")
}

func funcFilename(fn *ssa.Function) string {
	if fn == nil {
		return ""
	}
	prog := fn.Prog
	if prog == nil && fn.Pkg != nil {
		prog = fn.Pkg.Prog
	}
	if prog == nil || prog.Fset == nil {
		return ""
	}
	if fn.Pos().IsValid() {
		return prog.Fset.Position(fn.Pos()).Filename
	}
	if obj := fn.Object(); obj != nil && obj.Pos().IsValid() {
		return prog.Fset.Position(obj.Pos()).Filename
	}
	return ""
}

func waitWindowOf(spawner *ssa.Function, g ssa.Instruction) (ssa.Instruction, bool) {
	gi, ok := g.(*ssa.Go)
	if spawner == nil || !ok {
		return nil, false
	}
	wg := waitGroupOfGo(spawner, gi)
	if wg == nil {
		return nil, false
	}
	wait := findWaitAfter(spawner, gi, wg)
	if wait == nil {
		wait = findWaitPostDom(spawner, g, wg)
	}
	if wait == nil || !waitPostDominatesGo(g, wait) {
		return nil, false
	}
	return wait, true
}

func waitWindowAccesses(accesses []dataAccess, spawner *ssa.Function, g, wait ssa.Instruction, goro map[*ssa.Function]bool) []dataAccess {
	_ = goro
	var out []dataAccess
	for _, acc := range accesses {
		if acc.instr == nil {
			continue
		}
		fn := acc.instr.Parent()
		if fn == nil {
			continue
		}
		if fn != spawner {
			out = append(out, acc)
			continue
		}
		// Parent: drop happens-before this go and happens-after Wait.
		// Loop-body gos do not dominate the after-loop / before-Wait writes.
		if dominatesInstr(acc.instr, g) {
			continue
		}
		if dominatesInstr(wait, acc.instr) {
			continue
		}
		out = append(out, acc)
	}
	return out
}

func findWaitPostDom(fn *ssa.Function, g ssa.Instruction, wg ssa.Value) ssa.Instruction {
	if fn == nil || g == nil || wg == nil {
		return nil
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			call, ok := instr.(*ssa.Call)
			if !ok || !isWaitGroupMethod(call.Common(), "Wait") {
				continue
			}
			recv := stripToObject(recvOfCall(call.Common()))
			if recv != wg {
				continue
			}
			if waitPostDominatesGo(g, instr) {
				return instr
			}
		}
	}
	return nil
}

func waitPostDominatesGo(g, wait ssa.Instruction) bool {
	if g == nil || wait == nil || g.Parent() != wait.Parent() {
		return false
	}
	gb, wb := g.Block(), wait.Block()
	if gb == nil || wb == nil {
		return false
	}
	if gb == wb {
		return instrIndex(gb, g) < instrIndex(wb, wait)
	}
	if !canReachBlock(gb, wb) {
		return false
	}
	return !canReachExitAvoiding(gb, wb)
}

func isReceiverPointerLoad(u *ssa.UnOp) bool {
	if u == nil || u.Op != token.MUL {
		return false
	}
	return structOf(u.Type()) != nil && typeIsIndirect(u.Type())
}

func isHarmonyDBType(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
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
	return obj != nil && obj.Name() == "DB" && obj.Pkg() != nil &&
		strings.Contains(obj.Pkg().Path(), "harmonydb")
}

func isDBClientCallee(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	switch calleeBaseName(fn) {
	case "Query", "QueryRow", "Exec", "Select", "Get", "Begin", "BeginTransaction",
		"Close", "Ping", "Prepare", "QueryContext", "ExecContext", "QueryRowContext",
		"SelectRow", "ExecRaw", "QueryRaw", "ReadOnly":
		return true
	}
	return false
}

func isAtomicSyncMethod(fn *ssa.Function, recv ssa.Value) bool {
	if fn == nil {
		return false
	}
	if isAtomicCallee(fn) {
		return true
	}
	if recv != nil && isAtomicValueType(recv.Type()) {
		return true
	}
	if fn.Signature != nil && fn.Signature.Recv() != nil && isAtomicValueType(fn.Signature.Recv().Type()) {
		return true
	}
	return false
}

func returnValueAliases(cell ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	if cell == nil {
		return nil
	}
	obj := stripToObject(cell)
	if obj == nil {
		return nil
	}
	retFns := map[*ssa.Function]bool{}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				ret, ok := instr.(*ssa.Return)
				if !ok {
					continue
				}
				for _, r := range ret.Results {
					if r == cell || r == obj || stripToObject(r) == cell || stripToObject(r) == obj {
						if functionSpawnsCell(fn, cell, obj) {
							retFns[fn] = true
						}
					}
				}
			}
		}
	}
	if len(retFns) == 0 {
		return nil
	}
	var out []ssa.Value
	seen := map[ssa.Value]bool{}
	add := func(v ssa.Value) {
		if v == nil || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				call, ok := instr.(*ssa.Call)
				if !ok {
					continue
				}
				cal := call.Common().StaticCallee()
				if cal == nil || !retFns[cal] {
					if cal != nil && cal.Origin() != nil && retFns[cal.Origin()] {
						add(call)
					}
					continue
				}
				add(call)
			}
		}
	}
	return out
}

func methodValueAliases(cell ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	if cell == nil {
		return nil
	}
	obj := stripToObject(cell)
	if obj == nil {
		obj = cell
	}
	var out []ssa.Value
	seen := map[ssa.Value]bool{}
	add := func(v ssa.Value) {
		if v == nil || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	scan := func(fn *ssa.Function) {
		if fn == nil {
			return
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				mc, ok := instr.(*ssa.MakeClosure)
				if !ok {
					continue
				}
				if !closureBindsValue(mc, cell, obj) {
					continue
				}
				cal, _ := mc.Fn.(*ssa.Function)
				if cal == nil {
					continue
				}
				for _, fv := range cal.FreeVars {
					add(fv)
				}
				isBound := strings.HasSuffix(cal.Name(), "$bound")
				isMethodVal := cal.Signature != nil && cal.Signature.Recv() != nil && len(mc.Bindings) > 0
				if !isBound && !isMethodVal {
					continue
				}
				if cal.Signature != nil && cal.Signature.Recv() != nil && len(cal.Params) > 0 {
					add(cal.Params[0])
				}
				// Bound wrappers are synthetic: chase the immediate method
				// they call, not the whole reachable *T method set.
				if !isBound {
					continue
				}
				for _, b := range cal.Blocks {
					for _, in := range b.Instrs {
						call, ok := in.(*ssa.Call)
						if !ok {
							continue
						}
						f := call.Common().StaticCallee()
						if f == nil || f.Signature == nil || f.Signature.Recv() == nil || len(f.Params) == 0 {
							continue
						}
						add(f.Params[0])
					}
				}
			}
		}
	}
	for fn := range funcs {
		scan(fn)
	}
	return out
}

func canReachBlock(from, to *ssa.BasicBlock) bool {
	if from == nil || to == nil {
		return false
	}
	if from == to {
		return true
	}
	seen := map[*ssa.BasicBlock]bool{from: true}
	q := []*ssa.BasicBlock{from}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		for _, s := range cur.Succs {
			if s == to {
				return true
			}
			if s == nil || seen[s] {
				continue
			}
			seen[s] = true
			q = append(q, s)
		}
	}
	return false
}

func canReachExitAvoiding(start, avoid *ssa.BasicBlock) bool {
	if start == nil || avoid == nil || start == avoid {
		return false
	}
	if len(start.Succs) == 0 {
		return true
	}
	seen := map[*ssa.BasicBlock]bool{start: true, avoid: true}
	q := append([]*ssa.BasicBlock{}, start.Succs...)
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if cur == nil || cur == avoid || seen[cur] {
			continue
		}
		if len(cur.Succs) == 0 {
			return true
		}
		seen[cur] = true
		q = append(q, cur.Succs...)
	}
	return false
}

func closureBindsValue(mc *ssa.MakeClosure, cell, obj ssa.Value) bool {
	if mc == nil {
		return false
	}
	for _, bind := range mc.Bindings {
		if bind == cell || bind == obj || stripToObject(bind) == cell || stripToObject(bind) == obj {
			return true
		}
	}
	return false
}

func functionSpawnsCell(fn *ssa.Function, cell, obj ssa.Value) bool {
	if fn == nil {
		return false
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			g, ok := instr.(*ssa.Go)
			if !ok || g.Common() == nil {
				continue
			}
			c := g.Common()
			for _, arg := range c.Args {
				if arg == cell || arg == obj || stripToObject(arg) == cell || stripToObject(arg) == obj {
					return true
				}
			}
			if mc, ok := c.Value.(*ssa.MakeClosure); ok {
				if closureBindsValue(mc, cell, obj) {
					return true
				}
			}
		}
	}
	return false
}

func goParamBindingsInstr(g ssa.Instruction, focus ssa.Value) []ssa.Value {
	gi, ok := g.(*ssa.Go)
	if !ok {
		return nil
	}
	return goParamBindings(gi, focus)
}

func hasWriteNotBeforeInstr(root ssa.Value, fn *ssa.Function, g ssa.Instruction) bool {
	gi, ok := g.(*ssa.Go)
	if !ok {
		return true
	}
	return hasWriteNotBefore(root, fn, gi)
}

func appendShareAliases(peers []sharedRoot, focus ssa.Value, funcs map[*ssa.Function]bool) []sharedRoot {
	seen := map[ssa.Value]bool{}
	for _, p := range peers {
		if p.val != nil {
			seen[p.val] = true
		}
	}
	for _, x := range siblingShareAliases(focus, funcs) {
		if x == nil || seen[x] {
			continue
		}
		seen[x] = true
		peers = append(peers, sharedRoot{val: x, reason: "share alias"})
	}
	return peers
}
