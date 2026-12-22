# What a passing check is allowed to mean

A check may accept concurrent access only when the reason is a rule of the
Go memory model or a documented rule of the standard library. If a check
cannot be stated as one of those rules, it does not clear a race. The code
can stay, for a later proof that really is that rule. It must not return
success meanwhile.

## Rules the checker may use

**Program order.** In one goroutine, a write that happens before a `go`
statement happens before that goroutine starts. That includes a write in
a caller, before every call that reaches the `go`: the caller and the
function that contains the `go` are the same goroutine. A write after
`go`, or in a caller that can also run while that goroutine is alive,
does not.

**The `go` statement copies its arguments.** A pointer-free value copied at
`go` is not the caller's variable. A map, slice, or pointer in that value
still refers to the caller's data. Closure capture is by reference, not a
copy, so a "snapshot" of a captured variable is not this rule.

**Distinct variables.** Each element of an array or slice is a distinct
variable, and each field of a struct is a distinct variable. Two constant
indexes are distinct only after adding the low bound of every reslice. A
subslice whose low and high are both constants is exactly those elements.
Half-open ranges `start = w*k`, `end = min((w+1)*k, n)` are disjoint for
distinct `w`, and so are tiles `dst[i*K:(i+1)*K]` when each goroutine owns
a pairwise-disjoint range of `i` and `K` does not change. An access that
is not inside one of those tiles is a different access, and the check
refuses. Any other non-constant bound is not this rule.

**Per-iteration loop variables (Go 1.22).** A variable declared in a loop
is a different variable on each iteration. A closure captures that
iteration's variable. A buffer allocated once and stored into on the next
iteration is the same variable.

**`sync.Mutex`.** For one mutex variable, the nth `Unlock` happens before
the return of the nth later `Lock`. A copy of the mutex is a different
variable. `TryLock` synchronizes only when it returns true. A call holds
the mutex across the call unless the callee may `Unlock` it. The cancel
function returned by `context.WithCancel`, `context.WithTimeout`, and
`context.WithDeadline` (and their `Cause` variants) is not such a callee:
package `context` documents that function as closing the context's `Done`
channel, its body is in the standard library, and the standard library
does not import the caller's package. A `func` value the checker cannot
trace to those constructors may be a function of this package, which can
name the mutex, so that call may unlock.

**`sync.RWMutex`.** `Unlock` happens before a later `Lock` or `RLock`
returns. `RUnlock` happens before a later `Lock` returns. Two `RLock`s do
not order two writes.

**`sync/atomic`.** Atomic operations on one variable synchronize with
atomic operations on that variable. A plain read or write of the same
variable does not. `atomic.Pointer` and `atomic.Value` synchronize the
pointer word, not the value it points at.

**`sync.WaitGroup`.** `Add` happens before the `go` and before `Wait`.
`Done` happens before the `Wait` that it unblocks returns. Access after
that `Wait` is ordered with the goroutine's access before `Done`. A
`Wait` on a different group is not this rule.

**`sync.Once`.** The return of the function passed to `Do` happens before
any later `Do` returns. `Do` runs that function once, so a `go` inside it
starts once. `Once` does not join that goroutine, and it does not order
the goroutine's later writes with anyone else. Only the callback may write the published data.
Readers may also access it after that same `Do` returns. Two callers
returning from `Do` have no ordering with respect to each other. The `Once`
may be a different variable from the one it orders. An access that skips
`Do` is not ordered.

**Channels.** A send happens before the corresponding receive completes.
The close of a channel happens before a receive that observes the close.
Those edges order the operations the checker can see. They do not make a
later write by the sender race-free. A unique index received from a channel,
used to address one element, and sent back on that channel is ordered by
those two edges: the next receive of that index cannot complete until the
send. Duplicate initial indexes, extra sends, and closed channels invalidate
this argument. A use after the send-back is not ordered.
A receive does not delete the code after it unless no instruction in the
package sends on or closes that channel. Accesses dominated by that
receive then do not run. A send the scan can miss is not this rule.

**Package initialization.** If package p imports q, q's init functions
finish before p's start. `main.main` starts after every init function.
A goroutine started during init is concurrent with `main`.

**One goroutine.** A data race is two concurrent conflicting accesses of
one variable. A variable whose every access is in one goroutine, or
happens before that goroutine's `go`, is not racing. The set is every
access when the field is unexported or the object does not leave the
package, and, when the object is returned, when every exported function,
promoted method, and function stored in an exported variable that can
reach it is included. A map, slice, or pointer field of a value-receiver
copy is still the caller's variable. The `go` is one execution when it is
not in a loop and not reached from two call sites of a function that does
not allocate the object, or the allocation is fresh on each call, or
`sync.Once` wraps the `go`. A second call, a loop, or an entry point that
was not included is still a race.

**The same mutex around a handoff.** A value removed from a slice under a
mutex and put back under that same mutex is exclusively held between the
two critical sections. `Unlock` happens before the next `Lock`, so the
next pop cannot run until the push. Writes while it is held, including
writes in the spawning goroutine before its `go`, are inside that
interval.

**Documented library types.** A standard library type the library documents
as safe for concurrent use (`sync.Mutex` itself, `context.Context`,
`sync.Map`, and the other anchors in `stdlibsafe.go`) may be shared.
Replacing that pointer after `go` is a write of the pointer word and races
with a method call on the old pointer. A type this checker derived, or a
`//safetylint:concurrentsafe` comment, is not that documentation.
`gorilla/websocket` documents one concurrent reader and one concurrent
writer per connection. The goroutine that calls `ReadMessage` or
`WriteMessage` counts, including the function that starts the other
goroutine. A second reader or a second writer is a race. A local `Conn`
with similarly named methods must prove its own synchronization.

## Not rules, so not accepts

These were accepts. Each one cleared a real race, or is the same kind of
guess. They no longer accept.

- "One goroutine in this file" without the closed access set and the
  single-execution conditions above. A second call, a loop, or another
  package's call does not disappear.
- A split of a slice whose bounds are not the constant, stride, or affine
  form above. "The loops look disjoint" is not that arithmetic.
- A pool or channel-token protocol whose send, receive, or mutex edges
  the checker cannot see.
- A curated reader/writer role table. The websocket contract above is the
  library's documented limit, not a table of function names.
- A stack pool popped under a lock, treated as exclusive after the unlock.
- A goroutine that only unlocks, classified by that shape. The mutex
  variable or the one-goroutine rule is the proof.
- "This channel is never sent on," when the scan can miss a `select`, a
  helper, or a value stored in a field.
- A captured struct treated as a private snapshot. The closure shares the
  variable.
- Derived `ConcurrentSafe`, when the derivation is "no access was collected"
  or "one goroutine seemed to own it." Exporting the fact still requires
  the mutex, atomic, or frozen-field rules above. An empty method that
  starts a writing closure is not safe.

`docs/next-memsafe.md` describes Curio shapes that are still open. They
become accepts only by being restated as one of the rules above, with the
index, the mutex variable, or the happens-before edge named. A new shape
that cannot be stated that way is another concern, not a new accept.
