# safetylint

An experimental Go analyzer for a strict sharing discipline.
**A clean run is not a memory-safety certificate.** The rules below
describe the intended guarantee. The implementation can still miss races,
including through aliases, dependencies, and unmodeled callbacks.

Go without `unsafe` / cgo is memory-safe when single-threaded, but not when
goroutines share mutable memory. safetylint refuses the escape hatches and
then refuses cross-goroutine sharing except via channels with
**freeze-after-send** for pointer-carrying values, or via a **proven guard**:
tied/`free-standing` mutexes, RWMutex Lock/RLock discipline, atomics-only
touches, const-index or stride-partitioned buffer writers, exclusive
channel-token / mutex-pool leases, curated one-reader/one-writer roles,
or a `ConcurrentSafe` type Fact.

Note: *Exotic* locking simply fails. Just like Escape analysis,
if you feel like getting complicated, I just haven't implemented your case yet. PRs are welcomed. Keep things in-package when you can.

This does validate some very complex software with a variety of caching mechanisms.
Take its findings seriously: it shows where your code doesn't follow a known-safe pattern, and it knows mutexes, atomics, channels, etc.
It is particularly touchy about `go funcPassedIn(&thing)` whose origins it cannot trace, which may be safe, but is usually a code smell. 

## Install / run

```bash
go install safetylint/cmd/safetylint@latest   # once published
# or from this repo:
go build -o safetylint ./cmd/safetylint
./safetylint ./...
```

Pass the same `-tags` you use for `go build` so constrained files match the
binary (comma- or space-separated). Example matching Curio’s `make curio-pdp`
/ `make skiff`:

```bash
./safetylint -tags "cunative nosupraseal skiff" -test=false ./cmd/skiff
```

Exit status is non-zero if any diagnostic is reported (via `multichecker`).

`//nolint:safetylint // reason` on the diagnostic line (or the line immediately above) suppresses that finding. Use `//nolint:nosharing` or `//nolint:nounsafe` to target one analyzer. Bare `//nolint` with no names does not suppress safetylint.

## Intended checks

1. **No language escape hatches** (`nounsafe`)
   - no `import "unsafe"`
   - no `import "C"` / cgo
   - no `.s` assembly in the package
   - no `//go:linkname` or `//go:cgo_*` directives
   - no `reflect` pointer laundering (`UnsafePointer`, `SliceHeader`, …)
   - Escape-hatch hits report that the code is **not verified**: check its
     safety and the adapter's safety yourself.

2. **No racy shared memory** (`nosharing`)
   - Memory shared with a goroutine via capture, argument, or global must be
     **provably read-only**, be `*sync.WaitGroup` / `*sync.Once` / `*sync.Mutex`,
     or pass the **guard cascade**:
     1. **one tied** `sync.Mutex` field in the **same or parent struct**,
        always locked at every access (including custom `Lock`/`Unlock`
        methods that always wrap that field);
     2. **one free-standing package** `sync.Mutex` / `*sync.Mutex` held at
        every access of that object;
     3. **`sync.RWMutex` discipline** (tied or free-standing): every write
        under `Lock`, every read under `Lock` or `RLock`;
     4. **atomics-only** concurrent touches (`sync/atomic`);
     5. **const-index partitioned** slice/array writers (disjoint indexes,
        no concurrent reads / header mutation);
     6. **consistent / per-field mutex**: one mutex (not necessarily a field
        of the accessed object) held at every touch, or a stable mutex per
        field (race-freedom, not multi-field atomicity);
     7. **frozen unexported fields** (stores only on a local Alloc that
        dominates every spawn in that function) do not need the lock and
        do not poison mutex proofs;
     8. **exclusive lease**: a channel token index into a buffer, or a
        value popped from a mutex-protected pool and pushed back under the
        same mutex;
     9. **stride range partition** `start=w*k`, `end=min((w+1)*k,n)` from a
        step-1 spawning loop, writes confined to `[start,end)`;
     10. **role partition** (curated `oneReaderOneWriter`, e.g. gorilla
         `*websocket.Conn`): at most one reader-role and one writer-role
         goroutine, no field access.
     A named type may be published as **`ConcurrentSafe`** when every
     mutable field is guarded / frozen / atomic / a channel / nested
     ConcurrentSafe and no unexported state escapes. Curated anchors
     cover GOROOT/module-cache types (`os.File`, `http.Client`/`Server`,
     `sql.DB`, `context.Context`, `sync.Map`, `singleflight.Group`,
     `pgxpool.Pool`, `hashicorp/golang-lru`, RPC client stubs).
     A declaration may also be annotated **`//safetylint:concurrentsafe`**.
     On a struct it is a trusted author assertion (the author owns the
     proof). On an interface it declares the documented contract "all
     implementations are safe for concurrent use" and is **checked**:
     invokes through the interface count as reads, and every conversion
     into it (`MakeInterface`, interface-to-interface, type assertion)
     must supply a provably ConcurrentSafe implementation or a
     pointer-free value — otherwise the conversion site is reported. The
     proof obligation moves to where the concrete type is visible.
     Different mutex fields of the same struct are not interchangeable
     for a *single* field (a field may not flip between two mutexes).
     Writes through separately heap-allocated objects reached only via
     pointer fields of the shared value do not count as writing that value
     (e.g. `cfg.DB.Query` does not write `*Cfg`); module-cache callees export
     `WritesParams` Facts so third-party pointer calls can be evaluated.
   - **InitOnly** registration helpers (package-level **map/slice** globals only,
     no spawn, init-only callers) may write those tables; importers must call
     them only from `init` / var initializers (`var _ = Reg(…)`).
   - Calls through interfaces and unknown function values may write
     `[]byte` arguments. A documented contract such as `io.Writer.Write`
     can permit sharing the input buffer for reading. A reader may update
     its own cursor even when it only reads the underlying data.
   - Dynamic `go fn(…)` is allowed when every same-package assignment to `fn`
     is a known local function/closure through **unexported** paths; exported
     setters/params cannot complete the set. Otherwise it is refused.
   - **WaitGroup fan-out/join**: result locals written by one worker (or
     read-only during the fan-out) with `Wait` before the parent uses them;
     a writing worker may not share the cell with a sibling reader/writer.
   - **`sync.Once`**: a global is exempt from freeze only when **every**
     write is inside the callback and reads are inside it or dominated by
     `Do` on the same object. `singleflight.Group` is treated as a sync object.
   - Deferred non-mutex calls do not drop freemu holds (e.g. `defer` close
     while a package mutex is held).
   - `mu.TryLock()` / `TryRLock()` only count as an acquire on CFG paths where
     the boolean result is proven true.
   - Values may move between goroutines through **channels**.
   - If a sent value contains pointers, those pointees are **frozen after
     send**: neither sender nor receiver may write through them afterward.
   - Pointer-free values copied by a channel may be mutated freely after send.

3. **Globals are init-then-freeze** (`nosharing`)

   In libraries and packages that spawn goroutines, plain globals may be written only
   where the write **provably happens before any goroutine could be running**:
   - in `init` functions and package `var` initializers,
   - in `main` (for `package main`) before the first *spawn point*,
   - in helpers provably called **only** from such pre-spawn points
     (unexported or in `package main`, address never taken, never a
     goroutine body).

   A *spawn point* is any `go` statement, any dynamic func-value call, any
   Fact-bearing spawner (`MaySpawn` / `MayShareParams`), or a curated stdlib
   server API (`http.ListenAndServe`, `Serve`, …) — not `http.HandleFunc` /
   `Handle` registration, and not every Fact-less or interface method call.
   After the first spawn point, globals are frozen:
   **reads stay legal**, and writes are refused unless the guard cascade
   proves a lock/atomic/partition (including a free-standing package mutex
   held at every touch), a fully Once-synchronized global, or an **InitOnly**
   registry helper (`InitOnly` Fact on exported map/slice writers that only
   mutate their receiver and are called only from init/`var`/pre-spawn).

   Soft value-copy API writes (`time.Time` methods and curated packages such
   as `golang.org/x/sync/singleflight`) do not count as shared-memory
   mutations. Deferred non-mutex calls do not drop held locks. Same-package
   generic helpers are followed like ordinary callees. After `WaitGroup.Wait`,
   locals that were only shared into completed waiters (and not touched by
   sibling goroutines unsoundly) are exclusive again. Fan-out under a
   WaitGroup may also share cells guarded by a **stack-local** free-standing
   mutex for the concurrent window; post-Wait parent access is exclusive.

4. **Cross-package share Facts** (`nosharing`)

   Exported functions that spawn and retain parameters publish `MayShareParams`
   Facts (mode `read`/`write`, optional tied mutex). Call sites are synthetic
   share events: post-call writes are refused unless under the Fact's tied
   `sync.Mutex`. Wrappers re-export Facts from callees. Stdlib / GOROOT
   packages are not Fact-analyzed (treated as unknown: no assumed retention;
   curated Serve/Listen APIs remain freeze spawn points).

   Curated async stdlib APIs (`time.AfterFunc`, `context.AfterFunc`,
   `sync.WaitGroup.Go`, `http.HandleFunc` / `Handle`,
   `os/signal.NotifyFunc`) treat callback closures as share events on their
   captures.

   If **init** starts concurrency, `main` and other non-init code are already
   post-spawn for global freeze. Globals touched by init-time goroutines are
   published as package `HotGlobals` Facts (mode + optional tied mutex).
   Init goroutines may **read** another package's frozen globals freely (not
   listed as `HotGlobals`, or hot read-only). Writes, and reads of write-hot
   globals, require that package's `HotGlobals` tied `sync.Mutex` held at the
   access (untraced cross-package init sharing otherwise).

### Proven `sync.Mutex` example

```go
type Counter struct {
    mu sync.Mutex
    n  int
}

func (c *Counter) Inc() {
    c.mu.Lock()
    defer c.mu.Unlock()
    c.n++
}
```

A free-standing package-level `sync.Mutex` counts when that **same** mutex is
held at every access of the shared object. If a struct has multiple mutex
fields, every access of a shared field must use the **same** tied mutex.

## Examples

```bash
./safetylint ./examples/safe/...          # clean
./safetylint ./examples/unsafe_race/...   # reports shared-memory write
```

## Tests

```bash
go test ./...
```

Corpora live under `internal/*/testdata/src/...` and use `analysistest`
`// want` annotations.

## Limitations (over-approximation)

safetylint prefers false rejections over missed races:

- Mutex proofs are **intra-procedural**: the lock and the access must be in
  the same function (caller-held locks are not inferred). Across functions,
  one **tied** mutex field (same struct type + field), or one free-standing
  package mutex, must protect every touchpoint of the shared memory.
- `TryLock` / `TryRLock` are not unconditional acquires; only paths where the
  result is proven true acquire the guard.
- Ownership hand-off where the **receiver** mutates channel-sent pointers is
  rejected (freeze-after-send, not transfer-of-mutability).
- Dynamic `go` callees (interfaces / function values) are rejected.
- Cross-package callees without a `MayShareParams` Fact are treated
  pessimistically for argument writes. Fact-less cross-package calls do
  **not** end the global-write phase; `go`, dynamic/interface calls,
  Fact-bearing spawners, and curated Serve/Listen/async APIs do.
- Stdlib / GOROOT packages are skipped for Fact export; curated async APIs
  (`time.AfterFunc`, `http.HandleFunc`, …) still share callback captures.
  Other hidden stdlib spawn+retain APIs remain a limitation until listed.
  Running on a Go toolchain newer than this tool's verified version warns
  that faults via new standard funcs may be possible.
- Library entry points may be called concurrently by an importer even
  when the library has no goroutines of its own. Unverified global writes
  propagate to importers through package facts.
- Alias analysis is conservative SSA def-use, not a full points-to analysis.
- Single-producer/single-consumer ring buffers (atomic cursors + wrap,
  e.g. a prefetch reader) are **not** recognized; they stay refused.
  The recognizer is not implemented because a loose match is the highest
  over-permissiveness risk in this set.

## Architecture

| Piece | Role |
|-------|------|
| `cmd/safetylint` | `multichecker` driver |
| `internal/nounsafe` | AST / package checks for escape hatches |
| `internal/nosharing` | SSA analysis of goroutine sharing, channel freeze, mutex guards, cross-package share Facts |

```
safetylint ./...
    ├─ nounsafe   (inspect AST)
    └─ nosharing  (buildssa → spawn roots → writes / freeze / mutex / Facts)
```

Runnable regression programs live under [cmd/safetylint/testdata](cmd/safetylint/testdata).
Run `go test -count=1 ./cmd/safetylint -run TestSafetyVerdicts` to check
the CLI verdicts. For a runtime witness, use
`go run -race ./cmd/safetylint/testdata/mixed`. The race detector reports
only executions it observes. The fixtures deliberately include data races.

### Alias regression tests

`go test -count=1 ./cmd/safetylint -run '^TestAlias'` checks 3,456 racy
programs and 253 safe controls with the native CLI. The matrix combines
12 ways to name the same storage on each side, three read/write pairings,
parent/worker or sibling goroutines, and four access forms. The test
requires a sharing diagnostic for each racy package. It does not depend
on scheduling or run the race detector in CI.

To inspect individual programs, supply a new directory for the generated
module and run a case with Go's race detector.

```bash
dir="$(mktemp -d)/matrix"
go test -count=1 ./cmd/safetylint -run '^TestAliasMatrix$' -args -matrix-dir="$dir"
(cd "$dir" && GOWORK=off go run -race ./field_parent_map_atomic_rw)
```

The additional SSA check looks for potentially conflicting accesses through
aliases, including pointers loaded from containers or returned by helpers.
It can refuse a program when it cannot distinguish separate locations.
Absence of a conflict in this check does not establish that two addresses
are disjoint. Dynamic calls, indirect effects across packages, and more
complex alias chains remain areas for further testing.
