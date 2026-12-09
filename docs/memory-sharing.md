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

## Platforms

| Platform | Images | Forks |
|---|---|---|
| Linux | copy-on-write | copy-on-write |
| Other platforms with `mmap` (macOS, BSDs) | copy-on-write | copy |
| Windows, `js/wasm` | every instance allocates its own memory; `SharedImage.Err` wraps `errors.ErrUnsupported` | `MapMemory` and `ForkMemory` fail |
