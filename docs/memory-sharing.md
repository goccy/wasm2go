# Copy-on-write instances

Most of what an instance of a large module costs is memory that is
identical in every instance and almost never written: data segments,
and the heap its runtime builds while starting up. wasm2go builds that
memory once per process and gives every instance a private
copy-on-write mapping of it.

```mermaid
flowchart LR
    B["build once<br/>(one throwaway instance)"] --> I[("shared image<br/>unlinked file")]
    I -->|private CoW map| A["instance A"]
    I -->|private CoW map| C["instance B"]
    I -->|private CoW map| D["instance C"]
    A -. "written pages only" .-> PA["private pages"]
```

Read-only pages stay physically shared; only a page a guest writes
becomes private.

## Two kinds of image

| | `NewSharedImage` | `NewSharedSnapshot` |
|---|---|---|
| Keeps | the data segments | the whole initialized instance: memory and globals |
| New instance | `NewWithMemory`, re-runs its initialization | `NewFromSnapshot`, re-runs nothing |
| Shares | static tables | static tables and the started runtime's heap |
| Start-up work per instance | initialization | none |
| Caveat | the image carries nothing above the data segments | `build()` must leave the instance at rest; whatever it did is done for all |

A snapshot holds no function references: what the guest wrote into its
tables, and into globals of type `funcref` or `externref`, is not
carried over, and a new instance has both as the module declares them.
The same holds for `ForkMemory`; the guest's own `fork` copies them.

Measured on one large embedding (instances created in a 4 GiB container
until the kernel kills the process): about a hundred instances without
an image, several times that with the data-segment image, and an order
of magnitude more with the snapshot.

## Forking an instance

| API | Does |
|---|---|
| `MapMemory(ceiling)` | returns anonymous memory for an instance, charged as it is written |
| `ForkMemory(m)` | returns the memory, `memory.size` and globals a fork of `m` runs in |
| `CopyForker` | the `WASIConfig.Fork` that gives the guest's `fork` a duplicate instance |

On Linux (amd64, arm64, riscv64, loong64) `ForkMemory` is
copy-on-write: the duplicate is a private mapping of the parent's
image, and only the pages the parent has written are copied. Elsewhere
the duplicate is a copy.

## Several instances on one shared memory

A module whose memory is shared (the threads proposal) can run as several
instances of the module on that one memory, each on a goroutine of its
own and each with its own globals and tables: one instance per CPU of a
guest built for that, for example. The host makes the first instance, and
each other one with `NewWithMemory`, given the first's memory and its
size, and joins it to the first:

| API | Does |
|---|---|
| `JoinAgent(m, agent)` | makes `agent` one more agent of `m`'s instance: they share the memory's size and its wait queue, so the `memory.atomic.notify` of either ends the other's `memory.atomic.wait`, and their atomic operations take their locked forms |
| `WaitNotify(m, addr)` | parks a wait of the host's on `addr`, which an agent's `memory.atomic.notify` (or `Notify`) ends, so that the host can wait for the agents together with events of its own |
| `Notify(m, addr, count)` | ends up to `count` waits on `addr`, the agents' and the host's |
| `EndAgents(m, end)` | ends every wait on the memory, the agents' (which panic with `end`, for the host to recover where it runs them) and the host's, as the instance's end does; a thread that the guest started ends with its wait, and nothing is left to recover |

The slice that `Memory` returns for a shared memory is as long as the
memory can grow. Where memory is a reservation, only the bytes below the
memory's present size (`GrowMemory(m, 0)` pages) are accessible: a host that
touches what follows them faults, as the guest does. A shared memory on a
mapping handed in (`MapMemory`, `SharedImage.Memory`) is accessible as far as
the mapping reaches.

The host runs the joined instances and waits for them itself
(`ThreadsWait` counts only the threads of `wasi_thread_spawn`). The joined
instances use the first instance's WASI host, and only the first gives the
memory back (`ReleaseMemory`). `NewWithMemory` runs a joined instance's start
function before `JoinAgent` joins it, so the memory must be initialized by
then. It also copies the data segments whose place an
[imported global](cli.md#imports) gives, and the active ones after them, over
what the first instance has written there.

## Platforms

| Platform | Images | Forks |
|---|---|---|
| Linux | copy-on-write | copy-on-write |
| Other platforms with `mmap` (macOS, BSDs) | copy-on-write | copy |
| Windows, `js/wasm` | every instance allocates its own memory; `SharedImage.Err` wraps `errors.ErrUnsupported` | `MapMemory` and `ForkMemory` fail |

On 64-bit Linux, macOS and Windows the memory of an instance is a
[guarded reservation](security.md), which is not on the Go heap:

- A constructor that is handed a Go slice copies it into a reservation of
  the instance's own. It uses in place what `Memory` (of an instance or an
  image), `MapMemory` and `ForkMemory` return.
- `ReleaseMemory` gives back a reservation the instance made. An instance
  that is only dropped keeps it until the garbage collector runs, which does
  not see how large it is. On Windows all of the memory counts against what
  the system can commit, also the pages that were never written.
- If the guest starts threads (`wasi_thread_spawn`), call `ThreadsWait(m)`
  before `ReleaseMemory`: a thread can run on after the call that started it,
  and for a while after the end of the instance, and it crashes the process
  without the memory. `ThreadsWait` returns when all of these threads have
  ended; no other code of the instance may run during the call. It is in the
  package of the module, or in its package `base` if the output has several.
- `ThreadsWait` ends no thread. A thread returns by itself, or ends once the
  guest has ended the instance (`proc_exit`): at once in a
  `memory.atomic.wait`, otherwise when it next makes a call such as `fd_read`,
  `fd_pwrite`, `poll_oneoff` or `sched_yield`. A thread that only computes, or
  makes only calls such as `clock_time_get` and `fd_seek`, runs on, and
  `ThreadsWait` waits for it; with [`-step-budget`](security.md#cpu-limits),
  `Interrupt` stops such threads, too.
- An export that reaches `proc_exit` panics with a `*WasiExitError`, also for
  status 0: recover from it before you call `ThreadsWait`.
- What an image's `Memory`, `MapMemory` and `ForkMemory` return, the host
  gives back with `UnmapMemory`; the garbage collector never does.
- The memory of an instance is valid as long as that instance is reachable,
  also for the instances it was handed to.
