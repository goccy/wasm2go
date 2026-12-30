# Command-line reference

```sh
wasm2go -i module.wasm -o module.go -pkg mymodule -import example.com/proj/mymodule
wasm2go -i large.wasm -out-dir ./mymodule -pkg mymodule -import example.com/proj/mymodule
wasm2go -dump -i module.wasm
```

The output shape (single file or package chain, data sidecar, WASI
runtime) is derived from the input.

## Input and output

| Flag | Description |
|---|---|
| `-i` | Input wasm file (default: stdin). |
| `-o` | Output Go file (default: stdout). Single-file output only. |
| `-out-dir` | Output directory. Required when the function bodies exceed 1 MiB. Existing files are overwritten but never removed: generate with a new version of wasm2go into an empty directory, since a file it no longer writes would still be built. |
| `-pkg` | Go package name (default: `wasm2go`). |
| `-import` | Go import path of the generated package (required). |
| `-dump` | Print a summary of the module instead of generating code. |

## Exports and dead code

| Flag | Description |
|---|---|
| `-entry-exports` | Comma-separated exports that are dead-code-elimination roots; `NONE` for none. Also limits the per-export wrappers, and gives a named exported global an accessor. |
| `-bulk-export-prefix` | Emit exports matching `<prefix><svc>_<mt>` as standalone `Inv_<svc>_<mt>` functions, so the linker drops unused ones. |
| `-keep-dead-funcs` | Disable dead-code elimination. |

## Sandbox

| Flag | Description |
|---|---|
| `-step-budget` | Count steps, for `SetStepLimit`, `Steps` and `Interrupt`. See [Security model](security.md#cpu-limits). |
| `-memory64-max` | The most bytes a memory64 memory without a declared maximum may grow to (default 4 GiB). |
| `-memory64-instance-limit` | Give each instance of a memory64 module a limit of its own (`NewWithWASIReserve`'s `reserveBytes`, or the length of the memory handed in): its accesses are compared with that limit, loaded from the instance, and it reserves only that much address space plus the guard. A shared memory, which never moves, is reserved at that limit at once and grows no further. Off by default: every instance then reserves the module's limit plus the guard, and accesses are compared with a constant. |

## Code generation

| Flag | Description |
|---|---|
| `-pure` | Emit Go bodies only: no assembly, no architecture build constraints. |
| `-outline` | Outline loops of at least this many SSA values into their own functions (0 disables). |
| `-simd-unroll` | Unroll eligible SIMD loops by this factor (2..8; 0 disables). |
| `-fuse-loops` | Fuse countdown loops around fused SIMD regions into single assembly splices. On amd64, such a loop of a memory64 module that would leave memory traps before its first iteration, so the stores of its earlier iterations are not done. |
| `-fuse-loop-unroll` | In-splice unroll factor for fused loops (2..8; 0 disables). |
| `-f16-table` | Replace the reads of the module's f16->f32 lookup table (found from the module) with the conversion instruction. Only for a module whose table holds the IEEE conversion whenever it is read: the translator cannot know what memory holds at run time. |
| `-fast-math` | Allow assembly splices that trade wasm bit-exactness for native-style rounding. |
| `-asm-overrides` | Path of an [assembly-override](asm-overrides.md) manifest. |
| `-direct-asm` | Comma-separated functions to emit through the direct assembly backend. |

## Diagnostics

| Flag | Description |
|---|---|
| `-promotion-report` | Write the memory-promotion report (JSON) to this path. |
| `-fuse-debug` | Print SIMD fusion diagnostics to stderr. |
