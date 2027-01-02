# Security model

A translated module is ordinary Go code in your process, so isolation
cannot come from a separate engine. wasm2go builds it into the generated
code instead, in three layers.

| Layer | Threat | Mechanism | Cost |
|---|---|---|---|
| [Memory](#memory-confinement) | the guest reads or writes host memory | guarded address-space reservation | none for wasm32; one compare per memory64 access |
| [Host access](#host-access) | the guest opens files, sockets or processes | deny-by-default WASI configuration | none |
| [CPU](#cpu-limits) | the guest never returns | step budget and `Interrupt` | opt-in (`-step-budget`) |

## Memory confinement

```
            the instance's reservation (PROT_NONE address space)
┌──────────────────────┬───────────────────────────┬──────────────────┐
│ committed pages      │ not yet grown             │ guard            │
│ read / write         │ faults                    │ faults           │
└──────────────────────┴───────────────────────────┴──────────────────┘
0                 memory.size                    limit        limit + 4 GiB + 64 KiB
```

- **Where**: 64-bit Linux, macOS and Windows. Each linear memory sits at
  the start of a reservation of its limit plus a 4 GiB + 64 KiB guard.
- **wasm32**: the limit is 4 GiB. A base plus a u32 address plus a u32
  offset cannot leave the reservation, so accesses carry **no check**.
- **memory64**: the limit is the maximum the memory declares, or 4 GiB if it
  declares none of at most 2^47 bytes; a module that needs more must declare
  it (wasm-ld: `--max-memory`). Each access compares its address with that constant; the
  guard covers its offset and width. Redundant compares are removed,
  and a strided loop is compared once on entry. Measured cost on a
  memory-heavy memory64 workload (Perl): 1.3%.
- **Faults become traps**: an access outside the instance's own pages
  faults, and the export entry points turn the fault into one error,
  `wasm: memory access out of bounds`.
- **`memory.grow`** commits pages in place. The memory never moves and
  never grows past the limit.
- **Not yet safe on Windows**: when a goroutine faults, Windows writes the
  registers of the CPU onto its stack, and Go leaves too little room for
  them ([golang/go#81238](https://github.com/golang/go/issues/81238)). On a
  CPU with AMX these are about 12 KB, where Go leaves 4 KB. A fault near the
  end of the stack becomes a trap as elsewhere, but it can also damage memory
  of the host process, or end it. On other CPUs these are less than half as
  much. We have not seen a crash on one, but with AVX-512 there is hardly
  any room left. This concerns every fault that a Go program recovers from,
  and needs a fix in Go.

Other hosts (32-bit, other Unix) have no reservation: linear memory
lives on the Go heap, memory64 accesses are compared with `memory.size`
exactly, and nothing else confines an out-of-bounds access to the
instance's memory. Run untrusted guests on 64-bit Linux or macOS, and on
64-bit Windows only with a version of Go that fixes the issue above.

## Host access

The zero `WASIConfig{}`, which `New()` uses, gives the guest no
arguments, no environment, no filesystem, no network, and no process
spawn. Every capability is a field the embedder sets:

| Capability | Granted by |
|---|---|
| Files | `FS` (`HostFS(dir)` is confined to `dir` by `os.Root`; any wrapper is a policy) |
| Network | `NetAccess`, `Dial`, `Listen`, `Resolve` hooks, asked per operation |
| Processes | `Exec` hook, asked with the full command |
| Identity, clock, signals | `Process`, `MonotonicClock`, `Signals` (isolated values when nil) |

See [WASI runtime](wasi.md) for the full reference.

## CPU limits

Translate with `-step-budget` (`Options.StepBudget`) and the module
counts its steps: one per pass through a loop header, one per call, and one
per 64 bytes or table entries that a bulk instruction such as `memory.fill`
writes.

| API | Effect |
|---|---|
| `m.SetStepLimit(n)` | the code panics with `ErrStepLimit` after `n` more steps |
| `m.Interrupt()` | the code panics with `ErrInterrupted`; callable from any goroutine |
| `m.Steps()` | the steps taken so far |

- **Deterministic**: the same calls with the same inputs take the same
  number of steps, unlike a timer.
- **Cheap**: the count lives in a local variable and is tested only in
  loops and where functions start; the budget is drawn in slices of 65536
  steps.
- **Preemptible**: taking a slice is also a point where the Go runtime
  can preempt the goroutine.

```go
m.SetStepLimit(10_000_000)
defer func() {
	if err, ok := recover().(error); ok && errors.Is(err, mymodule.ErrStepLimit) {
		// the guest ran out of budget
	}
}()
m.Run()
```

A `context.Context` stops the code through `Interrupt`:

```go
release := context.AfterFunc(ctx, m.Interrupt)
defer func() {
	if !release() {
		// ctx is done: Run was stopped, or a later call will be. Drop m.
	}
}()
m.Run() // panics with ErrInterrupted after ctx is done
```

- **Steps, not time**: the code stops at the first test after its steps are
  spent; an interrupt leaves it at most 65536 more. All bulk instructions
  up to that test still run to their ends, however many steps they take. A
  host function and `memory.atomic.wait` take no steps of their own,
  however long they run.
- **It stays until it stops a call**: the steps count across calls, so an
  interrupt that comes too late for one call stops a later one, not
  always the next.
- **In the middle of the work**: the instance takes calls again, but its
  memory and globals are as the stop left them, possibly in the middle
  of the guest's `malloc`. Use a new instance unless the guest is made
  for this.
- **For good with threads**: while a thread that the guest started runs, an
  interrupt or the step limit ends the instance. Each thread stops within as
  many steps, or at once in a `memory.atomic.wait`, possibly after the call
  of the host has ended, and so do later calls.

A function replaced by an [assembly override](asm-overrides.md) takes no
steps.

## Limits of a module

The translator refuses a module with a section of more than 256 MiB, a
function body of more than 32 MiB, a function type with more than 1000
parameters or results, or a function with more than 50,000 locals, its
parameters included. It takes memory for the bytes of the module that are
there, not for the sizes that the module states.

Small modules can still need much: the translator takes memory for each local of
a function at each of its loops, more than 1 GB for 50,000 locals and 100 loops,
which fit into a few hundred bytes. Limit the memory and the time of a process
that translates modules you do not trust.
