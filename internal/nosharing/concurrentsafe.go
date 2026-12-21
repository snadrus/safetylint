package nosharing

import (
	"fmt"
	"go/token"
	"go/types"
	"os"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

// concurrentSafeAnchors lists (pkg path, type name) pairs whose documented
// API is safe to share across goroutines. Used for GOROOT / module-cache
// types that are not Fact-analyzed.
var concurrentSafeAnchors = map[string]map[string]bool{
	"os": {
		"File": true,
		// Process methods (Signal/Kill/Wait) are documented safe for
		// concurrent use alongside exec.Cmd.Wait.
		"Process": true,
	},
	"net": {
		// Closing a Listener/Conn from another goroutine is the documented
		// way to unblock Accept/Read (net.Listener contract).
		"Listener": true,
		"Conn":     true,
	},
	"net/http": {
		"Client": true,
		"Server": true,
	},
	"database/sql": {
		"DB": true,
	},
	"context": {
		"Context": true,
	},
	"sync": {
		"Map": true,
	},
	"golang.org/x/sync/singleflight": {
		"Group": true,
	},
	"github.com/jackc/pgx/v5/pgxpool": {
		"Pool": true,
	},
	// Connection-pool DB handle over pgxpool, documented for concurrent use
	// (same contract as database/sql.DB). Derivation is blocked only by its
	// exported Once-guarded debug fields.
	"github.com/curiostorage/harmonyquery": {
		"DB": true,
		"Tx": true,
	},
	// JSON-RPC client stubs: safe for concurrent use like net/http.Client.
	"github.com/ethereum/go-ethereum/ethclient": {
		"Client": true,
	},
	"github.com/filecoin-project/lotus/api": {
		"Chain":    true,
		"FullNode": true,
		"Gateway":  true,
	},
	"github.com/hashicorp/golang-lru": {
		"Cache": true,
	},
	"github.com/hashicorp/golang-lru/v2": {
		"Cache": true,
	},
}

func isConcurrentSafeValue(v ssa.Value) bool {
	if v == nil {
		return false
	}
	return isConcurrentSafeType(nil, v.Type())
}

// isConcurrentSafeValuePass is the Fact-aware variant: anchors plus
// ConcurrentSafe Facts imported from other packages.
func isConcurrentSafeValuePass(pass *analysis.Pass, v ssa.Value) bool {
	if v == nil {
		return false
	}
	return isConcurrentSafeType(pass, v.Type())
}

func (a *analyzer) isConcurrentSafeValue(v ssa.Value) bool {
	if v == nil {
		return false
	}
	// Anchors and imported Facts only. Same-package derived ConcurrentSafe
	// does not skip go-site analysis: unexported fields are still writable
	// by sibling functions in the defining package. Annotated types do skip:
	// the author asserts the whole-package discipline.
	var pass *analysis.Pass
	if a != nil {
		pass = a.pass
		if tn := namedTypeName(v.Type()); tn != nil && a.annotatedSafe[tn] {
			return true
		}
	}
	return isConcurrentSafeType(pass, v.Type())
}

func namedTypeName(t types.Type) *types.TypeName {
	if t == nil {
		return nil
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
		return nil
	}
	return n.Obj()
}

func isConcurrentSafeType(pass *analysis.Pass, t types.Type) bool {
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
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	if concurrentSafeAnchors[obj.Pkg().Path()][obj.Name()] {
		return true
	}
	if pass != nil && obj != nil {
		var fact ConcurrentSafe
		if pass.ImportObjectFact(obj, &fact) {
			return true
		}
	}
	return false
}

func (a *analyzer) exportConcurrentSafeFacts() {
	if a.pkg == nil || a.pass == nil || !factsEnabled() {
		return
	}
	if a.localConcurrentSafe == nil {
		a.localConcurrentSafe = map[*types.TypeName]bool{}
	}
	a.deriveConcurrentSafeTypes()
	for tn := range a.localConcurrentSafe {
		if tn != nil && tn.Exported() {
			a.pass.ExportObjectFact(tn, &ConcurrentSafe{})
			if os.Getenv("SAFETYLINT_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "nosharing: %s: concurrentsafe %s\n", a.pass.Pkg.Path(), tn.Name())
			}
		}
	}
}

// deriveConcurrentSafeTypes publishes ConcurrentSafe for named struct types
// whose methods prove every mutable field is guarded, frozen, atomic, a
// channel, or itself ConcurrentSafe. Fail closed: exported plain fields,
// unexported escape, or any unguarded access refuse the Fact.
func (a *analyzer) deriveConcurrentSafeTypes() {
	if a.pkg == nil || a.pass == nil {
		return
	}
	byType := map[*types.TypeName][]*ssa.Function{}
	for _, fn := range a.funcs {
		if fn == nil || fn.Signature == nil || fn.Signature.Recv() == nil {
			continue
		}
		tn := namedTypeName(fn.Signature.Recv().Type())
		if tn == nil || tn.Pkg() != a.pass.Pkg {
			continue
		}
		byType[tn] = append(byType[tn], fn)
	}
	changed := true
	for changed {
		changed = false
		for tn, methods := range byType {
			if a.localConcurrentSafe[tn] {
				continue
			}
			if a.typeIsConcurrentSafe(tn, methods) {
				a.localConcurrentSafe[tn] = true
				changed = true
			}
		}
	}
}

func (a *analyzer) typeIsConcurrentSafe(tn *types.TypeName, methods []*ssa.Function) bool {
	if tn == nil || len(methods) == 0 {
		return false
	}
	st := structOf(tn.Type())
	if st == nil {
		return false
	}
	if a.exportedPlainFields(st) {
		return false
	}
	funcs := map[*ssa.Function]bool{}
	var addFn func(*ssa.Function)
	addFn = func(f *ssa.Function) {
		if f == nil || funcs[f] {
			return
		}
		funcs[f] = true
		for r := range reachableFuncs(f, f.Pkg) {
			if !funcs[r] {
				addFn(r)
			}
		}
		// Closures defined in methods (Add's returned remove func) hold the
		// receiver's locks for helpers they call; they must be visible both
		// as access sites and as callers for hold inheritance.
		for _, anon := range f.AnonFuncs {
			addFn(anon)
		}
	}
	for _, m := range methods {
		addFn(m)
	}
	if unexportedFieldEscapes(methods, st) {
		return false
	}
	var accesses []dataAccess
	seen := map[ssa.Instruction]bool{}
	var recv0 ssa.Value
	for _, m := range methods {
		if m == nil || len(m.Params) == 0 {
			continue
		}
		recv := m.Params[0]
		if recv0 == nil {
			recv0 = recv
		}
		visiting := map[ssa.Value]bool{}
		for _, acc := range collectDataAccessesDeepPass(a.pass, recv, funcs, visiting) {
			if seen[acc.instr] {
				continue
			}
			seen[acc.instr] = true
			accesses = append(accesses, acc)
		}
		// Heap-escaped receivers (*t = recv) hide field writes from the
		// Parameter; collect the **T cell so ConcurrentSafe is not derived
		// from an empty access list.
		for _, cell := range escapeAliasCells(recv, funcs) {
			single := singleStoreOfRecv(cell, recv, funcs)
			for _, acc := range collectDataAccessesDeepPass(a.pass, cell, funcs, visiting) {
				if seen[acc.instr] {
					continue
				}
				// The receiver spill (*t0 = recv at entry) and raw reloads
				// of the single-store cell move the pointer, not object
				// data; accesses through the reloaded pointer still count.
				if single && spillCellBookkeeping(cell, recv, acc) {
					continue
				}
				seen[acc.instr] = true
				accesses = append(accesses, acc)
			}
		}
	}
	accesses = filterFrozenReads(recv0, accesses, funcs)
	if len(accesses) == 0 {
		// The method body itself may not touch a field. A closure it
		// starts can still write the receiver (Start's goroutine
		// increments n). That write is not an empty type.
		if closureWritesReceiver(methods) {
			return false
		}
		return true
	}
	if a.allAccessesInherentlySafe(accesses) {
		return true
	}
	if recv0 == nil {
		return false
	}
	debugDerive := os.Getenv("SAFETYLINT_DEBUG") == "3"
	// Chan-typed cells (and other inherently safe fields) carry their own
	// synchronization: a once-under-lock initialized done channel read by
	// select outside the lock must not fail the tied-mutex proof.
	var rest []dataAccess
	for _, acc := range accesses {
		if acc.addr != nil && (isChanType(acc.addr.Type()) || a.fieldInherentlySafe(acc.addr.Type()) || a.fieldInherentlySafe(pointeeType(acc.addr.Type()))) {
			continue
		}
		rest = append(rest, acc)
	}
	if len(rest) == 0 {
		return true
	}
	ok := accessesGuardedType(recv0, rest, funcs)
	if !ok && debugDerive {
		fmt.Fprintf(os.Stderr, "deriveConcurrentSafe FAIL %s.%s\n", tn.Pkg().Path(), tn.Name())
		for _, acc := range rest {
			fn := acc.instr.Parent()
			fmt.Fprintf(os.Stderr, "  acc %s write=%v fn=%s instr=%v\n", a.pass.Fset.Position(acc.instr.Pos()), acc.write, fn.Name(), acc.instr)
		}
	}
	return ok
}

// singleStoreOfRecv reports that cell has exactly one store across funcs and
// it stores recv (the SSA receiver heap-escape for closures capturing it).
func singleStoreOfRecv(cell, recv ssa.Value, funcs map[*ssa.Function]bool) bool {
	stores := 0
	val := ssa.Value(nil)
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok || st.Addr != cell {
					continue
				}
				stores++
				val = st.Val
			}
		}
	}
	return stores == 1 && val == recv
}

func spillCellBookkeeping(cell, recv ssa.Value, acc dataAccess) bool {
	switch in := acc.instr.(type) {
	case *ssa.Store:
		return in.Addr == cell && in.Val == recv
	case *ssa.UnOp:
		return in.Op == token.MUL && in.X == cell
	}
	return false
}

// closureWritesReceiver reports a method closure that writes the receiver
// it captured. The type-level access list is built from the method body,
// which is only the go statement, so the field write would otherwise
// look like an empty, safe type.
func closureWritesReceiver(methods []*ssa.Function) bool {
	for _, m := range methods {
		if m == nil || len(m.Params) == 0 {
			continue
		}
		recv := m.Params[0]
		for _, anon := range m.AnonFuncs {
			if anon == nil {
				continue
			}
			for i, fv := range anon.FreeVars {
				if !closureBindsRecv(m, anon, i, recv) {
					continue
				}
				accs := collectDataAccessesDeep(fv, map[*ssa.Function]bool{anon: true}, map[ssa.Value]bool{})
				for _, acc := range accs {
					if acc.write {
						return true
					}
				}
			}
		}
	}
	return false
}

func closureBindsRecv(method, anon *ssa.Function, idx int, recv ssa.Value) bool {
	if method == nil || anon == nil {
		return false
	}
	for _, b := range method.Blocks {
		for _, instr := range b.Instrs {
			mc, ok := instr.(*ssa.MakeClosure)
			if !ok {
				continue
			}
			fn, _ := mc.Fn.(*ssa.Function)
			if fn != anon || idx >= len(mc.Bindings) {
				continue
			}
			bind := mc.Bindings[idx]
			if bind == recv || stripToObject(bind) == recv {
				return true
			}
			// The receiver is spilled to a local cell, and the closure
			// captures that cell.
			if al, ok := stripToObject(bind).(*ssa.Alloc); ok && allocStores(al, recv) {
				return true
			}
		}
	}
	return false
}

func allocStores(al *ssa.Alloc, val ssa.Value) bool {
	if al == nil || val == nil {
		return false
	}
	refs := al.Referrers()
	if refs == nil {
		return false
	}
	for _, ref := range *refs {
		st, ok := ref.(*ssa.Store)
		if ok && st.Addr == al && (st.Val == val || stripToObject(st.Val) == val) {
			return true
		}
	}
	return false
}

func (a *analyzer) exportedPlainFields(st *types.Struct) bool {
	if st == nil {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if !f.Exported() {
			continue
		}
		if a.fieldInherentlySafe(f.Type()) {
			continue
		}
		return true
	}
	return false
}

func (a *analyzer) fieldInherentlySafe(t types.Type) bool {
	if fieldInherentlySafe(t) {
		return true
	}
	if a == nil {
		return false
	}
	// Imported ConcurrentSafe Facts (cross-package promise.Promise etc.).
	if a.pass != nil && isConcurrentSafeType(a.pass, t) {
		return true
	}
	tn := namedTypeName(t)
	return tn != nil && a.localConcurrentSafe[tn]
}

func fieldInherentlySafe(t types.Type) bool {
	if t == nil {
		return false
	}
	if isNamedSyncType(t, "Mutex", "RWMutex", "WaitGroup", "Once", "Cond", "Map") {
		return true
	}
	if isChanType(t) || isAtomicValueType(t) {
		return true
	}
	return isConcurrentSafeType(nil, t)
}

func (a *analyzer) allAccessesInherentlySafe(accesses []dataAccess) bool {
	if len(accesses) == 0 {
		return true
	}
	for _, acc := range accesses {
		if isAtomicAccess(acc) {
			continue
		}
		if acc.addr != nil && (isChanType(acc.addr.Type()) || a.fieldInherentlySafe(acc.addr.Type()) || a.fieldInherentlySafe(pointeeType(acc.addr.Type()))) {
			continue
		}
		if !acc.write {
			continue
		}
		return false
	}
	return true
}

func unexportedFieldEscapes(methods []*ssa.Function, st *types.Struct) bool {
	want := ""
	if st != nil {
		want = st.String()
	}
	var escape bool
	var walk func(*ssa.Function)
	walk = func(fn *ssa.Function) {
		if fn == nil || escape {
			return
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Return:
					for _, r := range in.Results {
						if fieldAddrUnexported(r, want) {
							escape = true
							return
						}
					}
				case *ssa.Send:
					if fieldAddrUnexported(in.X, want) {
						escape = true
						return
					}
				case *ssa.Store:
					if fieldAddrUnexported(in.Val, want) {
						escape = true
						return
					}
				}
			}
		}
		for _, anon := range fn.AnonFuncs {
			walk(anon)
		}
	}
	for _, m := range methods {
		walk(m)
	}
	return escape
}

func fieldAddrUnexported(v ssa.Value, wantStruct string) bool {
	fa, ok := v.(*ssa.FieldAddr)
	if !ok {
		return false
	}
	st := structOf(fa.X.Type())
	if st == nil || (wantStruct != "" && st.String() != wantStruct) {
		return false
	}
	if fa.Field < 0 || fa.Field >= st.NumFields() {
		return false
	}
	f := st.Field(fa.Field)
	if token.IsExported(f.Name()) {
		return false
	}
	if fieldInherentlySafe(f.Type()) {
		return false
	}
	return true
}
