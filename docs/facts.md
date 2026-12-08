# What a passing check is allowed to mean

A check may accept concurrent access only when the reason is a rule of the
Go memory model or a documented rule of the standard library. If a check
cannot be stated as one of those rules, it does not clear a race. The code
can stay, for a later proof that really is that rule. It must not return
success meanwhile.

## Rules the checker may use

**Program order.** In one goroutine, a write that happens before a `go`
statement happens before that goroutine starts. A write after `go` in the
same goroutine does not.

**The `go` statement copies its arguments.** A pointer-free value copied at
`go` is not the caller's variable. A map, slice, or pointer in that value
still refers to the caller's data. Closure capture is by reference, not a
copy, so a "snapshot" of a captured variable is not this rule.

**Distinct variables.** Each element of an array or slice is a distinct
variable, and each field of a struct is a distinct variable. Two constant
indexes are distinct only after adding the low bound of every reslice. A
subslice whose low and high are both constants is exactly those elements.
Non-constant bounds are not this rule.

**Per-iteration loop variables (Go 1.22).** A variable declared in a loop
is a different variable on each iteration. A closure captures that
iteration's variable. A buffer allocated once and stored into on the next
iteration is the same variable.

**`sync.Mutex`.** For one mutex variable, the nth `Unlock` happens before
the return of the nth later `Lock`. A copy of the mutex is a different
variable. `TryLock` synchronizes only when it returns true.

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
any later `Do` returns. `Once` does not join a goroutine that function
started.

**Channels.** A send happens before the corresponding receive completes.
The close of a channel happens before a receive that observes the close.
Those edges order the operations the checker can see. They do not make a
later write by the sender race-free. A receive does not delete the code
after it unless every way to send or close that channel has been ruled
out. Partial "nothing sends" scans are not that rule.

**Package initialization.** If package p imports q, q's init functions
finish before p's start. `main.main` starts after every init function.
A goroutine started during init is concurrent with `main`.

**Documented library types.** A standard library type the library documents
as safe for concurrent use (`sync.Mutex` itself, `context.Context`,
`sync.Map`, and the other anchors in `stdlibsafe.go`) may be shared.
A type this checker derived, or a `//safetylint:concurrentsafe` comment,
is not that documentation.

## Not rules, so not accepts

These were accepts. Each one cleared a real race, or is the same kind of
guess. They no longer accept.

- One goroutine in this package owns the object (`singleOwner`, per-field
  owner). Nothing in the language makes a second call, a loop, or another
  package's call disappear.
- `sync.Once` plus "the goroutine is the only writer." `Once` runs the
  callback once. It does not own the fields the callback's goroutine
  keeps writing.
- Stride and affine splits of a slice, and any split whose bounds are
  not constants. "The loops look disjoint" is not "these indexes are
  different constants."
- A pool or channel-token lease. Handing a buffer out and getting it back
  is a protocol on top of the channel rule. The protocol is not itself a
  happens-before edge unless the send and the receive are the edges.
- A curated reader/writer role table.
- A stack pool popped under a lock, treated as exclusive after the unlock.
- A goroutine that only unlocks, classified by its shape.
- One reader and one writer on a `websocket.Conn`, taken from the library's
  advice rather than from a happens-before edge the checker sees.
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
