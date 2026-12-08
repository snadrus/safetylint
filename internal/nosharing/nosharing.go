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
	"go/ast"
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

The nosharing analyzer proves the absence of data races under a channel-only
sharing discipline, with proven lock / atomic / partition exceptions:

  - Memory shared with a goroutine via capture, argument, or global must be
    provably read-only, be *sync.WaitGroup / *sync.Once / *sync.Mutex, be
    context.Context / *net/http.Server (stdlib concurrent protocols), or pass
    the guard cascade: tied sync.Mutex field (including Lock/Unlock/RLock/
    RUnlock methods that always wrap that field); free-standing package
    Mutex/RWMutex held at every touch; RWMutex Lock writes / Lock|RLock reads;
    concurrent touches only via sync/atomic; const-index or stride-partitioned
    slice/array writers; a consistent (possibly non-tied) mutex; per-field
    mutexes; exclusive channel-token / pool leases; or a curated
    one-reader/one-writer role contract. ConcurrentSafe types (derived or
    curated: os.File, http.Client/Server, sql.DB, context, sync.Map, …)
    may be shared without caller-side synchronization. TryLock/TryRLock
    only count on proven-true paths.
  - Values may transfer between goroutines through channels. If a sent value
    contains pointers, those pointees are frozen after send: no further writes
    through the sender's or receiver's view of that memory are allowed.
  - In packages that spawn goroutines, package globals are frozen once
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
	generated           map[string]bool          // filenames with a Code generated marker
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
	a.checkGlobalFreeze(reported)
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
	if a.posInGeneratedFile(pos) {
		// Generated code (protobuf lazy rawDesc init, gRPC service tables)
		// synchronizes through protoimpl internals the analyzer cannot see;
		// diagnostics there are noise the author cannot act on. Analysis
		// still runs for cross-file effects.
		return
	}
	a.pass.Reportf(pos, "%s", msg)
}

// posInGeneratedFile reports whether pos falls in a file carrying the
// standard "Code generated ... DO NOT EDIT." marker.
func (a *analyzer) posInGeneratedFile(pos token.Pos) bool {
	if a.pass == nil || !pos.IsValid() {
		return false
	}
	if a.generated == nil {
		a.generated = map[string]bool{}
		for _, f := range a.pass.Files {
			if ast.IsGenerated(f) {
				a.generated[a.pass.Fset.Position(f.Pos()).Filename] = true
			}
		}
	}
	return a.generated[a.pass.Fset.Position(pos).Filename]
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
		if isChanType(root.val.Type()) {
			continue
		}
		if isWhitelistedSync(root.val) || isSyncMutex(root.val) || isSyncRWMutex(root.val) || a.isConcurrentSafeValue(root.val) {
			// WaitGroup/Once/Mutex/RWMutex objects are pure synchronization.
			// context.Context and *http.Server are stdlib-safe to share.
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
		// Struct/array value snapshots captured into a goroutine and only
		// read there: ignore spawner reassignment of the capture cell
		// (loop-local map lookups under a lock, Go 1.22+ per-iteration vars).
		if writtenAfter && !writtenInGoro && valueSnapshotReadOnly(root.val, spawner, g) {
			writtenAfter = false
		}
		// Per-iteration loop-local Alloc: the go captures this iteration's
		// cell; post-go whole-cell stores are the next iteration's instance.
		if loopLocalCellOK(root.val, spawner, g) {
			writtenAfter = false
		}
		// A read after <-ch does not run when nothing in the package sends
		// on ch. The goroutine then does not touch root.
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
			// Atomics-only first on this root alone (denylist Filter): peer
			// unions must not demand a mutex for pure atomic.Pointer cells.
			accs := appendConflictingEscapes(root.val, collectDataAccessesDeep(root.val, allFuncs, map[ssa.Value]bool{}), allFuncs, reachable)
			if atomicsOnlyAccesses(accs) {
				a.markProved(seen, root.val, roots, spawner, g, allFuncs)
				continue
			}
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
	// *xs[0]++ and atomic.Pointer.Load do not name the alloc they write.
	// The root list never sees it, so a proof of the slice header would
	// not be a proof of the int.
	if !reportedAt(reported, g.Pos()) && indirectPointerRace(spawner, g, reachable, allFuncs) {
		a.reportAt(reported, g.Pos(), "shared memory loaded pointer written without channel transfer and no proven lock/atomic/partition guard (indirect)")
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

// mainLineProofsOK is the guard cascade landed on main: cancel-unlock,
// buffer and stack checkout, Once-wrapped single owner, websocket pairs,
// and spawn-scoped own-field guards.
func (a *analyzer) mainLineProofsOK(root ssa.Value, peers []sharedRoot, spawner, callee *ssa.Function, g *ssa.Go, reachable, allFuncs map[*ssa.Function]bool) bool {
	ctor := allocParentOf(root, spawner, g)
	preShare := a.funcsHappensBeforeGo(spawner, g)
	// bufferPoolCheckoutOK and objectGuardedOwnRootsAfter are not used here:
	// they accept bad_lease_after, io.ReadFull races, and ConcurrentSafe
	// field rebinds. Range and affine partitions run on this branch's
	// access lists inside the guard cascade instead.
	switch {
	case cancelUnlockerOK(root, callee):
		return true
	case lockedStackCheckoutOK(root, spawner, g, reachable):
		return true
	case singleGoroOwnOK(root, spawner, g, reachable, allFuncs, ctor, preShare):
		return true
	case websocketPairOK(peers, spawner, g, reachable):
		return true
	default:
		return false
	}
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
