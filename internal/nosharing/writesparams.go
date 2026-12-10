package nosharing

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

// exportParamWriteFacts publishes WritesParams on functions in this package
// so other packages can decide whether a pointer call mutates its argument.
// partialOnly limits export to partial writers (some pointer-ish params
// written, some not — the fr32.Pad shape) and pure readers (Read set,
// no params). All-write functions stay unpublished: the caller's pessimistic
// default already covers them, and publishing every function would drown
// analysistest fixtures.
func (a *analyzer) exportParamWriteFacts(partialOnly bool) {
	if a.pass == nil || !factsEnabled() {
		return
	}
	for _, fn := range a.funcs {
		if fn == nil || fn.Parent() != nil || len(fn.Blocks) == 0 {
			continue
		}
		obj := funcObject(fn)
		if obj == nil || !obj.Exported() {
			continue
		}
		fact := a.computeWritesParams(fn)
		// Partial writers (one pointer param written, another not) and
		// pure readers. A missing fact stays pessimistic, so a reader must
		// publish Read or every call site looks like a write. Functions
		// that write every pointer param still publish nothing.
		if readsOnly(fn, fact) {
			fact.Read = true
		}
		if partialOnly && !partialWriter(fn, fact) && !fact.Read {
			continue
		}
		a.pass.ExportObjectFact(obj, fact)
	}
}

// partialWriter reports a function that writes at least one non-receiver
// pointer-ish parameter while leaving another unwritten (the fr32.Pad
// src/dest shape). Methods that only write their receiver are skipped —
// the pessimistic caller default already covers them.
func partialWriter(fn *ssa.Function, fact *WritesParams) bool {
	if fn == nil || fact == nil || len(fact.Params) == 0 {
		return false
	}
	pointerish := 0
	for _, p := range fn.Params {
		if p != nil && mayContainPointers(p.Type()) {
			pointerish++
		}
	}
	written := len(fact.Params)
	if fact.Recv {
		written++
	}
	return written < pointerish
}

// readsOnly reports a function that takes at least one pointer-ish
// parameter and writes through none of them, receiver included.
func readsOnly(fn *ssa.Function, fact *WritesParams) bool {
	if fn == nil || fact == nil || fact.Recv || len(fact.Params) > 0 {
		return false
	}
	for _, p := range fn.Params {
		if p != nil && mayContainPointers(p.Type()) {
			return true
		}
	}
	return false
}

func (a *analyzer) computeWritesParams(fn *ssa.Function) *WritesParams {
	fact := &WritesParams{}
	funcs := map[*ssa.Function]bool{fn: true}
	if fn != nil && fn.Pkg != nil {
		for f := range goroutineReachableFrom(fn, fn.Pkg) {
			funcs[f] = true
		}
	}
	for i, p := range fn.Params {
		if p == nil || !mayContainPointers(p.Type()) {
			continue
		}
		// The parameter itself is often only stored into a spill cell
		// (closure capture, address taken). Writes happen through the
		// loaded copy and through goroutines the function starts.
		written := a.paramWritten(p, funcs)
		if !written {
			continue
		}
		if fn.Signature.Recv() != nil && i == 0 {
			fact.Recv = true
		} else {
			idx := i
			if fn.Signature.Recv() != nil {
				idx = i - 1
			}
			fact.Params = append(fact.Params, idx)
		}
	}
	return fact
}

// paramWritten reports whether any copy of p — the parameter, a load from
// a cell it was stored into, or a closure free var bound to that cell — is
// written in funcs, including writes through pointer, map, and slice fields
// reached from that copy. A nested map update is a write through the
// parameter even though the map is its own allocation.
func (a *analyzer) paramWritten(p ssa.Value, funcs map[*ssa.Function]bool) bool {
	var pass *analysis.Pass
	if a != nil {
		pass = a.pass
	}
	roots := []ssa.Value{p}
	aliases := shareValueAliases(p, funcs)
	// The alias walk gives up past its cap. An unseen copy may be written.
	if len(aliases) >= maxRootAliases {
		return true
	}
	for _, r := range aliases {
		if r.val != nil {
			roots = append(roots, r.val)
		}
	}
	visiting := map[ssa.Value]bool{}
	for _, r := range roots {
		for _, acc := range collectDataAccessesDeepPass(pass, r, funcs, visiting) {
			if acc.write {
				return true
			}
		}
	}
	// A value parameter is copied into a local. Storing that copy does
	// not write the caller, but a map update or slice-element store
	// through the copy still mutates the caller's references.
	for _, spill := range valueSpills(p, funcs) {
		for _, acc := range collectDataAccessesDeepPass(pass, spill, funcs, visiting) {
			if spillSharesWrite(acc, spill) {
				return true
			}
		}
	}
	return false
}

// valueSpills reports locals the value parameter is copied into.
// Pointer parameters are shared references and are handled as aliases.
func valueSpills(p ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	if p == nil || !mayContainPointers(p.Type()) {
		return nil
	}
	if _, ok := p.Type().Underlying().(*types.Pointer); ok {
		return nil
	}
	var out []ssa.Value
	seen := map[ssa.Value]bool{}
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok || st.Val != p {
					continue
				}
				al, ok := stripToObject(st.Addr).(*ssa.Alloc)
				if !ok || al == nil || seen[al] {
					continue
				}
				seen[al] = true
				out = append(out, al)
			}
		}
	}
	return out
}

// spillSharesWrite reports a write of a reference loaded out of the value
// copy: a map update, a slice element, or a pointer field. A store of the
// copy itself, or of one of its scalar fields, changes only the copy.
func spillSharesWrite(acc dataAccess, spill ssa.Value) bool {
	if !acc.write || spill == nil {
		return false
	}
	switch in := acc.instr.(type) {
	case *ssa.MapUpdate:
		return valueFromSpill(in.Map, spill)
	case *ssa.Store:
		if ia, ok := in.Addr.(*ssa.IndexAddr); ok {
			return valueFromSpill(ia.X, spill)
		}
		return pointerFieldFromSpill(in.Addr, spill)
	case *ssa.Call:
		return callWritesSpillRef(in.Common(), spill)
	case *ssa.Defer:
		return callWritesSpillRef(in.Common(), spill)
	default:
		return false
	}
}

func callWritesSpillRef(c *ssa.CallCommon, spill ssa.Value) bool {
	if c == nil {
		return false
	}
	for _, arg := range c.Args {
		if arg == nil || !valueFromSpill(arg, spill) {
			continue
		}
		switch arg.Type().Underlying().(type) {
		case *types.Map, *types.Slice, *types.Pointer:
			return true
		}
	}
	return false
}

func pointerFieldFromSpill(addr, spill ssa.Value) bool {
	u, ok := addr.(*ssa.UnOp)
	if !ok || u.Op != token.MUL {
		return false
	}
	fa, ok := u.X.(*ssa.FieldAddr)
	if !ok || fa.X == nil {
		return false
	}
	if fa.X != spill && stripToObject(fa.X) != stripToObject(spill) {
		return false
	}
	st, ok := underlyingStruct(fa.X.Type())
	if !ok || fa.Field < 0 || fa.Field >= st.NumFields() {
		return false
	}
	return typeIsSeparateRef(st.Field(fa.Field).Type())
}

func valueFromSpill(v, spill ssa.Value) bool {
	if v == nil || spill == nil {
		return false
	}
	spillObj := stripToObject(spill)
	seen := map[ssa.Value]bool{}
	for v != nil && !seen[v] {
		seen[v] = true
		if v == spill || (spillObj != nil && stripToObject(v) == spillObj) {
			return true
		}
		switch x := v.(type) {
		case *ssa.UnOp:
			v = x.X
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.Field:
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		case *ssa.Index:
			v = x.X
		case *ssa.Slice:
			v = x.X
		case *ssa.Lookup:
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

// writesParamsFact reports whether a WritesParams Fact answers whether c
// writes through v. known=false means no Fact (stay pessimistic).
func writesParamsFact(pass *analysis.Pass, c *ssa.CallCommon, v ssa.Value) (known, writes bool) {
	if pass == nil || c == nil || v == nil {
		return false, false
	}
	callee := c.StaticCallee()
	if callee == nil {
		return false, false
	}
	obj := funcObject(callee)
	if obj == nil {
		return false, false
	}
	var fact WritesParams
	if !pass.ImportObjectFact(obj, &fact) {
		return false, false
	}
	for i, arg := range c.Args {
		if arg != v {
			continue
		}
		recv := callee.Signature.Recv() != nil && i == 0
		idx := i
		if recv {
			idx = 0
		} else if callee.Signature.Recv() != nil {
			idx = i - 1
		}
		return true, fact.writesArg(recv, idx)
	}
	if c.IsInvoke() && c.Value == v {
		return true, fact.Recv
	}
	return true, false
}
