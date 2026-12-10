# Open sites, not the next accepts

A passing check has to be a rule in `docs/facts.md`: the memory model, or
a documented rule of the standard library. The shapes below are still open
in the annotated Curio snapshot. They become accepts only when restated as
one of those rules, with the mutex variable, the constant indexes, or the
happens-before edge named. A shape that cannot be stated that way stays a
concern.

One of the original sites is a real data race in Curio (`PeerHTTP.onConnect`,
and the same hole in `pipetest.PipeNode`) and is fixed in Curio, not by
weakening the checker. None of these sites should be cleared with a
Curio-specific special case.

## Per-field single owner

A field is not racing when every access of that field is in one goroutine
or happens-before its `go`, the field is unexported or every exported
entry point is in the set, and the `go` does not run twice. The Curio
objects below are still open: that closed set has not been shown for them.

`Provider.announceURLs` and `Provider.latest` are read and written only from
`startPublishing` / `publishHead` / `publishhttp`, which run on the one
goroutine started by `StartPublishing`. HTTP handlers on the same `Provider`
touch `providerInfos` under `p.mu`. The object-level proof fails because the
object is shared, then reports the unlocked slice store.

A field whose every access stays inside one goroutine is not racing with a
sibling field that is shared under a lock. The proof has to be per field.
Do not treat the slice store as guarded just because a different field is.

## Atomic cursor, disjoint slots

`PrefetchReader` publishes ring slots with `atomic.Uint64` cursors and plain
byte stores: the worker writes `buffer[(writePos+i)%n]` and then
`writePtr.Add`, and `Read` loads `writePtr` before it copies those bytes.
That is happens-before plus a disjoint index range, not a mutex.

The proof has to show the stored indexes stay inside the range the cursor
publishes, and that the atomic add/load orders the plain byte accesses.
`Close` nils `buffer` after the worker exits; a concurrent `Read` is a
separate question and is not this proof.

## A call that returned before this go

`go chainSched.Run` is preceded by constructor calls inside `buildPDPTasks`
(`NewWatcher*`, `NewProveTask`, `NewPDPv0Watcher`) that take the scheduler.
Those calls return before this `go`. `AppendTasks` calls `buildPDPTasks` too,
and that caller can run while a scheduler is already in `Run`, so dropping
every write in `buildPDPTasks` would hide a real race.

The proof has to be about this go: the call returned before it, and no other
static caller of that constructor can run concurrently with this goroutine.

## A retained value with an untouched field

`RegisterTasks` passes `*Deps` into `buildPDPTasks`, which starts the PDP
watcher, and the caller then stores `d.MachineID` and `d.EthSender`. Those
are distinct fields from the ones the watcher reads. The share check still
reports because a callee that retains the pointer is treated as touching the
whole value.

Accept the store when every access reachable from the retained goroutines is
on some other field, and a call or store with no field still rejects the
proof.

## Constructor stores happen-before the inner closure

`startPeering` fills the peering struct and then starts a closure; the inner
goroutine's spawner is that closure, so the fill looks like a write from
another function. `makeDealProvider` is the same shape for `DealProvider`:
the constructor stores, then `go checkMinerInfos`, and the spill of the
pointer is what gets reported.

A write that runs before every call reaching the `go` happens before that
goroutine, including through one spill of the pointer. Stores after the
`go`, and stores in some other caller that can run concurrently, still
count. These Curio sites stay open until that is shown for each of them.

## A copied callback

These gos call a `func` value, so the callee is not a static function:

- `deps/config/dynamic.go` `go notifier()`
- `lib/harmony_peer_http/peer.go` `go onConnect(...)`
- `harmony/harmonytask/test_support.go` and `pipetest/pipetest.go`
- `tasks/message/watch.go` `go fn()` over the copied `onLanded` slice

When the value was copied out of a locked field and every assignment of that
field in the package is a known function or a closure whose body is in the
package, analyze those bodies. A func value that arrives from another package,
or that is stored where an unknown write can replace it, stays unproven.

## Still split after the merge with main

Main and this branch proved overlapping shapes with different cascades.
The merged checker keeps this branch's access lists and adds main's
`//nolint:safetylint`, spawn-scoped helpers, range and affine partitions
(only when at least two goroutines own ranges), cancel-unlock, stack
checkout, Once-wrapped ownership, and websocket pairs.

These main fixtures are still reported, so they are not in `TestNosharing`:

- `good_frozen_field`, `good_iface_arg`, `good_start_gate`

Real races the checker reports: a parent element store, a parent element
read, or a return of the slice before `Wait` (`bad_affine_pad`,
`bad_affine_read`, `bad_affine_nowait`), a map field written by one
goroutine and read by another (`bad_once_goro_handler`), a func field
written through the pointer `start` returned (`bad_nested_promise`), a
plain field incremented on an object the spawner returns
(`bad_escape_reg`), an exported method or function that touches a field
a returned object's goroutine also uses (`bad_export_method`,
`bad_export_read`, `bad_export_wrap`, `bad_export_func`,
`bad_export_val`), and a nested map or a slice stored in a map updated
from two goroutines (`bad_inner_map`, `bad_inner_comma`, `bad_map_slice`,
`bad_field_inner`, `bad_range_inner`). A value-receiver method that
updates a map or slice inside the copied struct is a writer of that
parameter; the fact is left unpublished so callers stay pessimistic. A
pointer returned through a chain of wrappers, or stored in a global that
an exported function returns, is still reachable (`bad_export_twolevel`,
`bad_export_get`). A write through a pointer loaded from a slice, map,
struct field, bare cell, or `atomic.Pointer` is a write of the alloc that
was stored there (`bad_ptr_in_slice`, `bad_ptr_in_field`, `bad_ptr_in_map`,
`bad_bare_ptr`, `bad_atomic_target`). A second load (`**pp`) and
`atomic.Value` are the same kind of pointer (`bad_starstar`,
`bad_atomic_value`). Sending that pointer on a channel
does not make a later write by the sender safe (`bad_after_send`).
Calling the spawner twice, or once in a loop, starts two goroutines on
the object (`bad_start_twice`, `bad_start_loop`). A slice index is
counted from the reslice's low bound, so overlapping windows are not
disjoint (`bad_overlap_slice`). A mutex passed by value is a different
lock from the caller's (`bad_mutex_copy`).

`bad_cancel_unlock` and `bad_cancel_relock_write` hold the mutex across
the write. `bad_watcher_method` reads `n` only after a receive on a
channel nothing sends on, so that read does not run. `bad_initshare_write`
and `bad_iface_arg` write an unexported field from a single goroutine and
nothing else touches it. Those are not data races; the suite expects no
diagnostic.

## Left as they are

`harmony/harmonydb/admin_sql.go` imports `unsafe`. That is the escape-hatch
check, not a sharing proof.

`scripts/fiximports` passes the package-level `newline` slice to
`regexp.ReplaceAll`. The replacement is not mutated. Classifying that
argument as a write is why the global is reported. A pure reader of a
package-level `[]byte` is not a write of the global.
