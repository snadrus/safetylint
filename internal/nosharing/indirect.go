package nosharing

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// indirectPointerRace reports a write through a pointer loaded from a
// slice, map, struct field, or atomic.Pointer that another goroutine also
// writes. The pointer load is a different SSA value from the alloc, so the
// root list does not connect them. *xs[0]++ races with x++ when xs holds &x.
func indirectPointerRace(spawner *ssa.Function, g *ssa.Go, goro, all map[*ssa.Function]bool) bool {
	if g == nil || len(goro) == 0 {
		return false
	}
	slots := writeThroughSlots(goro, spawner)
	if len(slots) == 0 {
		return false
	}
	outside := writeThroughSlots(funcsExcept(all, goro), spawner)
	for _, slot := range slots {
		for _, o := range outside {
			if !slotsMatch(slot, o) {
				continue
			}
			if o.fn == spawner && instrBeforeGo(o.instr, g) {
				continue
			}
			return true
		}
		for _, al := range allocsInSlot(slot, all) {
			if allocWrittenOutside(al, spawner, g, goro, all) {
				return true
			}
		}
	}
	return false
}

type ptrSlot struct {
	base  ssa.Value
	kind  string
	idx   int64
	idxOK bool
	field int
	instr ssa.Instruction
	fn    *ssa.Function
}

func writeThroughSlots(funcs map[*ssa.Function]bool, spawner *ssa.Function) []ptrSlot {
	var out []ptrSlot
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				st, ok := instr.(*ssa.Store)
				if !ok {
					continue
				}
				slot, ok := writeThroughSlot(st.Addr)
				if !ok {
					continue
				}
				slot.base = canonicalBase(slot.base, spawner)
				if slot.base == nil {
					continue
				}
				slot.instr = st
				slot.fn = fn
				out = append(out, slot)
			}
		}
	}
	return out
}

func writeThroughSlot(addr ssa.Value) (ptrSlot, bool) {
	switch v := addr.(type) {
	case *ssa.TypeAssert:
		return writeThroughSlot(v.X)
	case *ssa.Extract:
		if ta, ok := v.Tuple.(*ssa.TypeAssert); ok && v.Index == 0 {
			return writeThroughSlot(ta.X)
		}
	case *ssa.ChangeType:
		return writeThroughSlot(v.X)
	case *ssa.Convert:
		return writeThroughSlot(v.X)
	case *ssa.Call:
		if recv, ok := atomicPtrCall(v, "Load"); ok {
			return ptrSlot{base: recv, kind: "atomic"}, true
		}
	case *ssa.Lookup:
		if _, ok := v.Type().Underlying().(*types.Pointer); !ok {
			return ptrSlot{}, false
		}
		idx, idxOK := constInt(v.Index)
		return ptrSlot{base: collectionBase(v.X), kind: "map", idx: idx, idxOK: idxOK}, true
	case *ssa.UnOp:
		if v.Op != token.MUL {
			return ptrSlot{}, false
		}
		switch inner := v.X.(type) {
		case *ssa.IndexAddr:
			elem := types.Unalias(inner.Type())
			p, ok := elem.(*types.Pointer)
			if !ok {
				return ptrSlot{}, false
			}
			if _, ok := p.Elem().Underlying().(*types.Pointer); !ok {
				return ptrSlot{}, false
			}
			idx, idxOK := constInt(inner.Index)
			return ptrSlot{base: collectionBase(inner.X), kind: "index", idx: idx, idxOK: idxOK}, true
		case *ssa.FieldAddr:
			if !fieldIsPointer(inner) {
				return ptrSlot{}, false
			}
			return ptrSlot{base: collectionBase(inner.X), kind: "field", field: inner.Field, idxOK: true}, true
		default:
			// *p, where p itself is the *T cell.
			if _, ok := v.Type().Underlying().(*types.Pointer); ok {
				return ptrSlot{base: collectionBase(v.X), kind: "ptr"}, true
			}
		}
	}
	return ptrSlot{}, false
}

func atomicPtrCall(c *ssa.Call, name string) (ssa.Value, bool) {
	if c == nil || c.Common() == nil {
		return nil, false
	}
	cal := c.Common().StaticCallee()
	if cal == nil || cal.Name() != name || cal.Signature == nil || cal.Signature.Recv() == nil {
		return nil, false
	}
	if !isAtomicValueType(cal.Signature.Recv().Type()) {
		return nil, false
	}
	recv := recvOfCall(c.Common())
	if recv == nil {
		return nil, false
	}
	return recv, true
}

func fieldIsPointer(fa *ssa.FieldAddr) bool {
	if fa == nil || fa.X == nil {
		return false
	}
	st, ok := underlyingStruct(fa.X.Type())
	if !ok || fa.Field < 0 || fa.Field >= st.NumFields() {
		return false
	}
	_, ok = st.Field(fa.Field).Type().Underlying().(*types.Pointer)
	return ok
}

func collectionBase(v ssa.Value) ssa.Value {
	seen := map[ssa.Value]bool{}
	for v != nil && !seen[v] {
		seen[v] = true
		switch x := v.(type) {
		case *ssa.UnOp:
			if x.Op == token.MUL {
				v = x.X
				continue
			}
			return v
		case *ssa.Slice:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		case *ssa.Convert:
			v = x.X
		default:
			return v
		}
	}
	return v
}

func canonicalBase(v ssa.Value, spawner *ssa.Function) ssa.Value {
	if v == nil {
		return nil
	}
	if fv, ok := v.(*ssa.FreeVar); ok && spawner != nil {
		cells := closureBindingCells(spawner, fv)
		if len(cells) == 1 {
			return cells[0]
		}
	}
	if o := stripToObject(v); o != nil {
		return o
	}
	return v
}

func slotsMatch(a, b ptrSlot) bool {
	if a.kind != b.kind || a.base == nil || b.base == nil {
		return false
	}
	if a.base != b.base && stripToObject(a.base) != stripToObject(b.base) {
		return false
	}
	switch a.kind {
	case "field":
		return a.field == b.field
	case "index", "map":
		if a.idxOK && b.idxOK && a.idx != b.idx {
			return false
		}
		return true
	default:
		return true
	}
}

func allocsInSlot(slot ptrSlot, funcs map[*ssa.Function]bool) []*ssa.Alloc {
	var out []*ssa.Alloc
	seen := map[*ssa.Alloc]bool{}
	add := func(v ssa.Value, kind string, idx int64, idxOK bool, field int) {
		if kind != slot.kind {
			return
		}
		if slot.kind == "field" && field != slot.field {
			return
		}
		if (slot.kind == "index" || slot.kind == "map") && slot.idxOK && idxOK && idx != slot.idx {
			return
		}
		al, ok := stripToObject(v).(*ssa.Alloc)
		if !ok || al == nil || seen[al] || al == slot.base {
			return
		}
		if _, isPtr := al.Type().Underlying().(*types.Pointer); !isPtr {
			return
		}
		seen[al] = true
		out = append(out, al)
	}
	if slot.kind == "atomic" {
		for _, v := range atomicStoredPtrs(slot.base, funcs) {
			add(v, "atomic", 0, false, 0)
		}
		return out
	}
	if slot.kind == "ptr" {
		// **pp loads p from pp, then x from p. Follow the pointer chain
		// a few steps; each stored alloc is the same memory the load writes.
		var frontier []ssa.Value
		frontier = append(frontier, valuesStoredIn(slot.base, funcs)...)
		seenVal := map[ssa.Value]bool{}
		for len(frontier) > 0 && len(seenVal) < 8 {
			val := frontier[0]
			frontier = frontier[1:]
			val = peelLoadedPtr(val)
			if val == nil || seenVal[val] {
				continue
			}
			seenVal[val] = true
			add(val, "ptr", 0, false, 0)
			if al, ok := stripToObject(val).(*ssa.Alloc); ok && al != nil {
				frontier = append(frontier, valuesStoredIn(al, funcs)...)
			}
		}
		return out
	}
	for _, val := range valuesStoredIn(slot.base, funcs) {
		digStoredPtrs(val, funcs, add, map[ssa.Value]bool{})
	}
	// Element stores directly on the cell (xs[0] = &x on the slice value).
	for _, st := range elementStores(slot.base, funcs) {
		add(st.val, st.kind, st.idx, st.idxOK, st.field)
	}
	return out
}

type elemStore struct {
	val   ssa.Value
	kind  string
	idx   int64
	idxOK bool
	field int
}

func valuesStoredIn(cell ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	if cell == nil {
		return nil
	}
	obj := stripToObject(cell)
	var out []ssa.Value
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
				if st.Addr == cell || stripToObject(st.Addr) == obj {
					out = append(out, st.Val)
				}
			}
		}
	}
	return out
}

func digStoredPtrs(v ssa.Value, funcs map[*ssa.Function]bool, add func(ssa.Value, string, int64, bool, int), seen map[ssa.Value]bool) {
	if v == nil || seen[v] {
		return
	}
	seen[v] = true
	switch x := v.(type) {
	case *ssa.Alloc:
		add(x, "alloc", 0, false, 0)
		for _, st := range elementStores(x, funcs) {
			add(st.val, st.kind, st.idx, st.idxOK, st.field)
		}
	case *ssa.Slice:
		for _, st := range elementStores(x.X, funcs) {
			add(st.val, st.kind, st.idx, st.idxOK, st.field)
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			for _, val := range valuesStoredIn(x.X, funcs) {
				digStoredPtrs(val, funcs, add, seen)
			}
		}
	default:
		for _, st := range elementStores(x, funcs) {
			add(st.val, st.kind, st.idx, st.idxOK, st.field)
		}
	}
}

func elementStores(base ssa.Value, funcs map[*ssa.Function]bool) []elemStore {
	if base == nil {
		return nil
	}
	obj := stripToObject(base)
	var out []elemStore
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Store:
					switch addr := in.Addr.(type) {
					case *ssa.IndexAddr:
						if !sameBase(collectionBase(addr.X), base, obj) {
							continue
						}
						idx, idxOK := constInt(addr.Index)
						out = append(out, elemStore{val: in.Val, kind: "index", idx: idx, idxOK: idxOK})
					case *ssa.FieldAddr:
						if !fieldIsPointer(addr) || !sameBase(collectionBase(addr.X), base, obj) {
							continue
						}
						out = append(out, elemStore{val: in.Val, kind: "field", field: addr.Field, idxOK: true})
					}
				case *ssa.MapUpdate:
					if !sameBase(collectionBase(in.Map), base, obj) {
						continue
					}
					idx, idxOK := constInt(in.Key)
					out = append(out, elemStore{val: in.Value, kind: "map", idx: idx, idxOK: idxOK})
				}
			}
		}
	}
	return out
}

func atomicStoredPtrs(ptr ssa.Value, funcs map[*ssa.Function]bool) []ssa.Value {
	obj := stripToObject(ptr)
	var out []ssa.Value
	for fn := range funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				c, ok := instr.(*ssa.Call)
				if !ok {
					continue
				}
				recv, ok := atomicPtrCall(c, "Store")
				if !ok || (recv != ptr && stripToObject(recv) != obj) {
					continue
				}
				args := c.Common().Args
				if len(args) == 0 {
					continue
				}
				// Receiver is Args[0] for a method. atomic.Value.Store
				// boxes the pointer in an interface.
				out = append(out, peelLoadedPtr(args[len(args)-1]))
			}
		}
	}
	return out
}

func sameBase(got, base, obj ssa.Value) bool {
	if got == nil {
		return false
	}
	if got == base || got == obj {
		return true
	}
	g := stripToObject(got)
	return g != nil && (g == base || g == obj)
}

func allocWrittenOutside(al *ssa.Alloc, spawner *ssa.Function, g *ssa.Go, goro, all map[*ssa.Function]bool) bool {
	if al == nil {
		return false
	}
	if spawner != nil && g != nil && hasWriteNotBefore(al, spawner, g) {
		return true
	}
	for fn := range all {
		if fn == nil || fn == spawner || goro[fn] {
			continue
		}
		if isWrittenIn(al, map[*ssa.Function]bool{fn: true}, true) {
			return true
		}
	}
	return false
}

func funcsExcept(all, drop map[*ssa.Function]bool) map[*ssa.Function]bool {
	out := map[*ssa.Function]bool{}
	for fn := range all {
		if fn != nil && !drop[fn] {
			out[fn] = true
		}
	}
	return out
}

func peelLoadedPtr(v ssa.Value) ssa.Value {
	seen := map[ssa.Value]bool{}
	for v != nil && !seen[v] {
		seen[v] = true
		switch x := v.(type) {
		case *ssa.MakeInterface:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		case *ssa.Convert:
			v = x.X
		case *ssa.TypeAssert:
			v = x.X
		default:
			return v
		}
	}
	return v
}

func constInt(v ssa.Value) (int64, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil {
		return 0, false
	}
	if c.Value.Kind() != constant.Int {
		return 0, false
	}
	return constant.Int64Val(c.Value)
}
