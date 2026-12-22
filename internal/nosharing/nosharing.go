// Package nosharing refuses cross-goroutine memory sharing except via
// channels with freeze-after-send semantics for pointer-carrying values,
// or via a proven lock/atomic/partition guard (north-star cascade).
//
// Provably read-only sharing is allowed. sync.WaitGroup, sync.Once, and
// sync.Mutex (as a lock object) are whitelisted as pure synchronization.
// TryLock/TryRLock only count on paths where their boolean result is proven true.
//
// Cross-package: functions that spawn and retain parameters export
// MayShareParams Facts; callers must not write those values after the call
// unless under a proven guard.
//
// Package globals follow an init-then-freeze discipline: in packages that
// spawn goroutines, globals may only be written before any goroutine could
// be running (init functions, main before the first spawn, and helpers
// provably called only from such points), or under a proven guard.
package nosharing

import (
	"fmt"
	"go/build"
	"go/token"
	"go/types"
	"os"
	"strings"

	"safetylint/internal/nolint"
	"safetylint/internal/toolver"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/ssa"
)

const Doc = `refuse memory shared between goroutines except via frozen channels

The nosharing analyzer checks sharing against rules derived from the Go
memory model and the sync library. A clean run can still miss races.
See docs/facts.md for the intended proof obligations.

  - Memory shared with a goroutine via capture, argument, or global must be
    provably read-only, be a sync object (WaitGroup, Once, Mutex, RWMutex),
    be a standard library type documented as safe for concurrent use, or
    match a memory-model rule: the same sync.Mutex (Unlock happens-before
    the next Lock), the same sync.RWMutex (writers take Lock; readers take
    Lock or RLock), every access to the variable a sync/atomic operation,
    distinct slice or array elements named by constant indexes, by a
    subslice whose low and high are both constants, or by the stride or
    affine ranges in docs/facts.md, a channel send/receive pair (including
    an index received, used, and sent back), or a single goroutine whose
    access set is closed and whose go does not run twice. Program order
    includes a write in a caller before every call that reaches the go.
    TryLock and TryRLock count only on the path where the boolean is true.
    Role tables, stack-pool checkout, and a captured-variable snapshot do
    not accept a race.
  - Values may transfer between goroutines through channels. If a sent value
    contains pointers, those pointees are frozen after send: no further writes
    through the sender's or receiver's view of that memory are allowed.
  - In libraries and packages that spawn goroutines, globals are frozen once
    concurrency may have begun: writes are allowed only in init functions,
    in main before the first spawn point (go, dynamic/interface call,
    Fact-bearing or curated stdlib spawner), in unexported helpers
    provably called only from such points, under a proven guard, or inside
    InitOnly registration helpers (callers must be init/var initializers).
    Reads of frozen globals remain legal.
  - Exported functions that spawn and retain parameters publish MayShareParams
    Facts. Call sites must treat those arguments as shared: no post-call
    writes unless under a proven guard. Wrappers re-export Facts.
  - Curated async stdlib APIs (time.AfterFunc, http.HandleFunc, …) share
    closure captures like Fact-bearing calls. Toolchains newer than this
    tool's verified Go version warn that new standard funcs may be unverified.
  - If init starts concurrency, main and other non-init code are already
    post-spawn for global freeze. Globals touched by init goroutines are
    published as package HotGlobals Facts (optional tied mutex). Init
    goroutines may read other packages' frozen globals; writes and reads of
    write-hot globals require that package's HotGlobals tied mutex held.
`

var Analyzer = &analysis.Analyzer{
	Name:     "nosharing",
	Doc:      Doc,
	Requires: []*analysis.Analyzer{buildssa.Analyzer},
	Run:      run,
	FactTypes: []analysis.Fact{
		new(MayShareParams),
		new(MaySpawn),
		new(InitOnly),
		new(HotGlobals),
		new(UnverifiedGlobals),
		new(WritesParams),
		new(ConcurrentSafe),
	},
}

// factsOff is set when FactTypes is cleared (SAFETYLINT_NO_FACTS=1). Kept
// separate from Analyzer to avoid an initialization cycle (Analyzer.Run
// eventually calls factsEnabled).
var factsOff bool

func init() {
	// SAFETYLINT_NO_FACTS=1 skips FactTypes so unitchecker only analyzes the
	// packages named on the command line (no SSA of the whole module cache).
	// Cross-package Facts are unavailable in this mode.
	if os.Getenv("SAFETYLINT_NO_FACTS") == "1" {
		Analyzer.FactTypes = nil
		factsOff = true
	}
}

func run(pass *analysis.Pass) (any, error) {
	// FactTypes causes this analyzer to run on all transitive imports.
	// Skip GOROOT packages entirely. Module-cache packages only export
	// WritesParams Facts so callers can evaluate third-party pointer calls
	// without running the full (pathological) sharing analysis there.
	if packageInGOROOT(pass) {
		return nil, nil
	}
	if only := os.Getenv("SAFETYLINT_ONLY"); only != "" {
		path := pass.Pkg.Path()
		if path != only && !strings.HasPrefix(path, only+"/") {
			return nil, nil
		}
	}
	toolver.WarnIfTooNew(pass)
	if os.Getenv("SAFETYLINT_DEBUG") == "1" {
		fmt.Fprintf(os.Stderr, "nosharing: analyzing %s facts=%v\n", pass.Pkg.Path(), factsEnabled())
	}
	ssainfo := pass.ResultOf[buildssa.Analyzer].(*buildssa.SSA)
	a := &analyzer{
		pass:                pass,
		pkg:                 ssainfo.Pkg,
		funcs:               ssainfo.SrcFuncs,
		localShare:          map[*types.Func]*MayShareParams{},
		localSpawn:          map[*types.Func]bool{},
		localInitOnly:       map[*types.Func]bool{},
		localConcurrentSafe: map[*types.TypeName]bool{},
	}
	// Author-asserted //safetylint:concurrentsafe types: collected and
	// exported before any analysis so same-package go sites see the Fact.
	a.collectAnnotatedSafe()
	if packageInModuleCache(pass) {
		a.exportParamWriteFacts(false)
		// ConcurrentSafe derivation lets importers drop accesses through
		// internally-synchronized dependency types (harmonyquery.DB).
		a.exportConcurrentSafeFacts()
		return nil, nil
	}
	a.run()
	if os.Getenv("SAFETYLINT_DEBUG") == "1" {
		fmt.Fprintf(os.Stderr, "nosharing: done %s\n", pass.Pkg.Path())
	}
	return nil, nil
}

func packageInGOROOT(pass *analysis.Pass) bool {
	if pass == nil || len(pass.Files) == 0 {
		return false
	}
	file := pass.Fset.Position(pass.Files[0].Pos()).Filename
	if file == "" {
		return false
	}
	goroot := build.Default.GOROOT
	if goroot == "" {
		return false
	}
	// Normalize for prefix check.
	return strings.HasPrefix(file, goroot) || strings.Contains(file, "/go/src/")
}

func packageInModuleCache(pass *analysis.Pass) bool {
	if pass == nil || len(pass.Files) == 0 {
		return false
	}
	file := pass.Fset.Position(pass.Files[0].Pos()).Filename
	if file == "" {
		return false
	}
	// GOPATH/pkg/mod and the module cache under $HOME/go/pkg/mod, etc.
	return strings.Contains(file, "/pkg/mod/") || strings.Contains(file, `\pkg\mod\`)
}

type analyzer struct {
	aliases             *aliasIndex
	pass                *analysis.Pass
	pkg                 *ssa.Package
	funcs               []*ssa.Function
	localShare          map[*types.Func]*MayShareParams
	localSpawn          map[*types.Func]bool
	localInitOnly       map[*types.Func]bool
	localHot            *HotGlobals
	initConcurrent      bool
	onceOK              map[*ssa.Global]bool
	localConcurrentSafe map[*types.TypeName]bool
	annotatedSafe       map[*types.TypeName]bool // //safetylint:concurrentsafe declarations
}

func (a *analyzer) run() {
	globals := make(map[*ssa.Global]bool)
	if a.pkg != nil {
		for _, m := range a.pkg.Members {
			if g, ok := m.(*ssa.Global); ok {
				globals[g] = true
			}
		}
	}

	reported := map[string]bool{}

	for _, fn := range a.funcs {
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				goInstr, ok := instr.(*ssa.Go)
				if !ok {
					continue
				}
				a.checkGo(goInstr, fn, globals, reported)
			}
		}
	}

	for _, fn := range a.funcs {
		if fn == nil {
			continue
		}
		a.checkChannelFreeze(fn, reported)
	}

	// Local InitOnly discovery runs even when Facts are disabled: same-package
	// registration helpers (var _ = Reg(...)) must still be allowed to write.
	a.exportInitOnlyFacts()
	if factsEnabled() {
		a.exportShareFacts()
		a.exportHotGlobals()
		a.exportConcurrentSafeFacts()
		// WritesParams lets importers classify calls to this package's
		// bodyless-at-their-analysis-time functions precisely. Partial
		// writers (fr32.Pad-style src/dest helpers) and pure readers are
		// exported; a function that writes every pointer parameter stays
		// unpublished so the caller default remains pessimistic.
		a.exportParamWriteFacts(true)
	}
	a.checkSafeInterfaceConversions(reported)
	a.checkShareFactCalls(reported)
	a.checkAsyncCallbackShares(reported)
	a.checkInitOnlyCalls(reported)
	before := len(reported)
	a.checkGlobalFreeze(reported)
	a.checkGlobalDependencies(len(reported) > before, reported)
	a.checkHotGlobalAccesses(reported)
}

func factsEnabled() bool {
	return !factsOff && os.Getenv("SAFETYLINT_NO_FACTS") != "1"
}

func (a *analyzer) exportObjectFact(obj types.Object, fact analysis.Fact) {
	if a == nil || a.pass == nil || obj == nil || fact == nil || !factsEnabled() {
		return
	}
	a.pass.ExportObjectFact(obj, fact)
}

func (a *analyzer) exportPackageFact(fact analysis.Fact) {
	if a == nil || a.pass == nil || fact == nil || !factsEnabled() {
		return
	}
	a.pass.ExportPackageFact(fact)
}

func (a *analyzer) reportAt(reported map[string]bool, pos token.Pos, format string, args ...any) {
	if a == nil || a.pass == nil {
		return
	}
	if nolint.Suppressed(a.pass, pos, "nosharing") {
		return
	}
	msg := fmt.Sprintf(format, args...)
	key := fmt.Sprintf("%d:%s", pos, msg)
	if reported[key] {
		return
	}
	reported[key] = true
	a.pass.Reportf(pos, "%s", msg)
}

func (a *analyzer) checkGo(g *ssa.Go, spawner *ssa.Function, globals map[*ssa.Global]bool, reported map[string]bool) {
	callees := a.goCallees(g)
	if len(callees) == 0 {
		a.reportAt(reported, g.Pos(), "goroutine with non-static callee: cannot prove memory safety")
		return
	}
	for _, callee := range callees {
		a.checkGoCallee(g, spawner, callee, globals, reported)
	}
}

func (a *analyzer) checkGoCallee(g *ssa.Go, spawner, callee *ssa.Function, globals map[*ssa.Global]bool, reported map[string]bool) {
	roots := collectRoots(g, callee, globals)
	allFuncs := map[*ssa.Function]bool{}
	for _, f := range a.funcs {
		if f != nil {
			allFuncs[f] = true
		}
	}
	roots = expandRootAliases(roots, allFuncs)
	// Explore the callee's package so cross-package go targets (e.g. s.Run)
	// still see writes inside the started goroutine.
	reachable := reachableFuncs(callee, callee.Pkg)
	seen := map[string]bool{}
	var unproven []sharedRoot

	for _, root := range roots {
		if isChanType(root.val.Type()) || isWhitelistedSync(root.val) || isSyncMutex(root.val) || isSyncRWMutex(root.val) || a.isConcurrentSafeValue(root.val) {
			// A type's method contract cannot protect ordinary stores to
			// the variable itself or its exported fields.
			if directSharedStore(root.val, spawner, g, reachable) {
				a.reportAt(reported, g.Pos(), "shared memory %s: direct mutation of a shared synchronization object or handle is not verified", root.describe())
			}
			continue
		}
		if isGlobalObject(root.val) {
			// Globals are covered package-wide by the init-then-freeze
			// analysis (checkGlobalFreeze), which also reports writes in
			// functions not reachable from any go statement.
			continue
		}
		if !mayContainPointers(root.val.Type()) && !isAddressableShared(root.val) {
			continue
		}

		writtenInGoro := a.writtenIn(root.val, reachable, true)
		writtenAfter := isWrittenAfterGo(root.val, spawner, g, a.funcs, reachable)
		// Go 1.22+: a variable declared in the loop is a different
		// variable on each iteration. The closure captures that one.
		if loopLocalCellOK(root.val, spawner, g) {
			writtenAfter = false
		}
		// A receive that cannot complete does not run the code after it.
		// The channel must have no send and no close anywhere this
		// package can reach, including a select or a helper.
		if goroutineAccessesAreDead(root.val, reachable, allFuncs) {
			continue
		}
		// WaitGroup fan-out/join: exclusive ownership of result locals after Wait
		// (also read-only captures while workers run). Only this root's cell —
		// not same-type sharePeers — may prove the join (same-type peers are
		// unrelated locals and would unsoundly silence races).
		if (writtenInGoro || writtenAfter) && waitGroupExclusiveOK(root.val, spawner, g, reachable) {
			continue
		}
		// WaitGroup + free-standing/local mutex during the fan-out; post-Wait
		// parent access is exclusive (treed_build / apiinfo healthyLk).
		if (writtenInGoro || writtenAfter) && waitGroupMutexOK(root.val, spawner, g, reachable) {
			continue
		}

		if writtenInGoro || writtenAfter {
			// Check atomic accesses together with the object's aliases.
			// A free variable can be atomic-only while its binding is not.
			// Same-object peers only (not same-type): unrelated *T locals must
			// not poison the lock proof. Pre-go construction stores in the
			// spawner are before the share and are ignored.
			// A proof covers this object's aliases only. src and dst are
			// both roots and stay separate.
			peers := sameObjectPeersGo(root.val, roots, spawner, g, allFuncs)
			if mutexGuardsGoRootsAfter(a.pass, peers, allFuncs, spawner, g, a.funcsHappensBeforeGo(spawner, g)) {
				a.markProved(seen, root.val, roots, spawner, g, allFuncs)
				continue
			}
			if a.mainLineProofsOK(root.val, peers, spawner, callee, g, reachable, allFuncs) {
				a.markProved(seen, root.val, roots, spawner, g, allFuncs)
				continue
			}
			unproven = append(unproven, root)
		}
	}
	// A proof of one name covers the same object checked earlier (the
	// caller's alloc and the callee parameter). A different object at
	// this go, even of the same type, stays unproved: src's read does
	// not make dst's overlapping writers safe.
	for _, root := range unproven {
		if seen[objectID(root.val)] {
			continue
		}
		a.markProved(seen, root.val, roots, spawner, g, allFuncs)
		if os.Getenv("SAFETYLINT_DEBUG") == "2" {
			fmt.Fprintf(os.Stderr, "checkGoCallee REPORT at %s root=%s spawner=%s callee=%s peers=%d\n",
				a.pass.Fset.Position(g.Pos()), root.describe(), spawner.Name(), callee.Name(),
				len(sameObjectPeersGo(root.val, roots, spawner, g, allFuncs)))
		}
		a.reportAt(reported, g.Pos(), "shared memory %s written without channel transfer and no proven lock/atomic/partition guard (%s)",
			root.describe(), root.reason)
	}
	// Only add a fallback diagnostic if the guard checks above did
	// not already explain why the launch is unverified.
	if !reportedAt(reported, g.Pos()) {
		for _, root := range roots {
			if uncheckedCapture(root.val, spawner, g, reachable) {
				a.reportAt(reported, g.Pos(), "shared memory %s: cannot prove safety of accesses through a captured alias", root.describe())
				break
			}
		}
	}
	// *xs[0]++ and atomic.Pointer.Load do not name the alloc they write.
	// The root list never sees it, so a proof of the slice header would
	// not be a proof of the int.
	if !reportedAt(reported, g.Pos()) && indirectPointerRace(spawner, g, reachable, allFuncs) {
		a.reportAt(reported, g.Pos(), "shared memory loaded pointer written without channel transfer and no proven lock/atomic/partition guard (indirect)")
	}
	if !reportedAt(reported, g.Pos()) {
		if x, y, ok := a.aliasConflict(g, reachable); ok {
			a.reportAt(reported, g.Pos(), "shared memory: cannot rule out conflicting accesses through aliases at %s and %s", a.pass.Fset.Position(x.instr.Pos()), a.pass.Fset.Position(y.instr.Pos()))
		}
	}
}

func reportedAt(reported map[string]bool, pos token.Pos) bool {
	prefix := fmt.Sprintf("%d:", pos)
	for key := range reported {
		if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

type sharedRoot struct {
	val    ssa.Value
	reason string
}

func (r sharedRoot) describe() string {
	if r.val == nil {
		return "<nil>"
	}
	if n, ok := r.val.(interface{ Name() string }); ok {
		return fmt.Sprintf("%s (%s)", n.Name(), r.val.Type())
	}
	return r.val.String()
}

// mainLineProofsOK is the two library rules that are not a mutex or a
// channel edge inside the guard cascade. sync.Once runs its callback
// once, so a go inside Do starts one goroutine; the fields that
// goroutine writes must have no other access. A websocket connection's
// documented contract is one concurrent reader and one concurrent writer.
func (a *analyzer) mainLineProofsOK(root ssa.Value, peers []sharedRoot, spawner, callee *ssa.Function, g *ssa.Go, reachable, allFuncs map[*ssa.Function]bool) bool {
	ctor := allocParentOf(root, spawner, g)
	preShare := a.funcsHappensBeforeGo(spawner, g)
	if singleGoroOwnOK(root, spawner, g, reachable, allFuncs, ctor, preShare) {
		return true
	}
	if websocketPairOK(peers, spawner, g, reachable) {
		return true
	}
	_ = callee
	return false
}

func staticCallee(c *ssa.CallCommon) *ssa.Function {
	if c.IsInvoke() {
		return nil
	}
	return c.StaticCallee()
}

func typeKey(v ssa.Value) string {
	return v.Type().String()
}

// objectID identifies one memory object. Same-object aliases share
// stripToObject; a second slice at the same go does not.
func objectID(v ssa.Value) string {
	if v == nil {
		return ""
	}
	obj := stripToObject(v)
	if obj == nil {
		obj = v
	}
	return fmt.Sprintf("%p", obj)
}

// markProved records root and its same-object peers as proved. Other
// roots at this go are separate objects and must be proved on their own.
func (a *analyzer) markProved(seen map[string]bool, root ssa.Value, roots []sharedRoot, spawner *ssa.Function, g *ssa.Go, funcs map[*ssa.Function]bool) {
	if root == nil {
		return
	}
	seen[objectID(root)] = true
	for _, p := range sameObjectPeersGo(root, roots, spawner, g, funcs) {
		if p.val != nil {
			seen[objectID(p.val)] = true
		}
	}
}

func isChanType(t types.Type) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	_, ok := t.(*types.Chan)
	return ok
}

// directSharedStore excludes initialization before the launch. Passing a
// value by copy to go is distinct from capturing its address.
func directSharedStore(root ssa.Value, parent *ssa.Function, g *ssa.Go, worker map[*ssa.Function]bool) bool {
	scope := map[*ssa.Function]bool{parent: true}
	for fn := range worker {
		scope[fn] = true
	}
	for v := range deriveOwnAddrs(root, scope) {
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			st, ok := ref.(*ssa.Store)
			if !ok || st.Addr != v || !scope[st.Parent()] || (isChanType(root.Type()) && v != root) {
				continue
			}
			if st.Parent() != parent || (!instrBeforeGo(st, g) && !instrAfterJoin(st, parent, g)) {
				return true
			}
		}
	}
	return false
}
