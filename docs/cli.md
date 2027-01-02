# Command-line reference

```sh
wasm2go -i module.wasm -o module.go -pkg mymodule
wasm2go -i large.wasm -out-dir ./mymodule -pkg mymodule
wasm2go -dump -i module.wasm
```

The output shape (single file or package chain, data sidecar, WASI
runtime) is derived from the input.

## Input and output

| Flag | Description |
|---|---|
| `-i` | Input wasm file (default: stdin). |
| `-o` | Output Go file (default: `module.go` in `-out-dir`, or stdout without `-out-dir`). Single-file output only. |
| `-out-dir` | Output directory. Required when the function bodies exceed 1 MiB. Existing files are overwritten but never removed: generate into an empty directory with a new version of wasm2go, and when the module has grown past that size, since a file it no longer writes would still be built. |
| `-pkg` | Go package name (default: `wasm2go`). |
| `-import` | Go import path of the generated package (default: that of the output directory in its module). Used only for the output of several packages, which import each other, and with `-dwarf-lines`. |
| `-dump` | Print a summary of the module instead of generating code. |

## Exports and dead code

| Flag | Description |
|---|---|
| `-entry-exports` | Comma-separated exports that are dead-code-elimination roots; `NONE` for none. Also limits the per-export wrappers, and gives a named exported global, table, memory or tag an accessor. |
| `-bulk-export-prefix` | Emit exports matching `<prefix><svc>_<mt>` as standalone `Inv_<svc>_<mt>` functions, so the linker drops unused ones. |
| `-keep-dead-funcs` | Disable dead-code elimination. |

## Sandbox

| Flag | Description |
|---|---|
| `-step-budget` | Count steps, for `SetStepLimit`, `Steps` and `Interrupt`. See [Security model](security.md#cpu-limits). |
| `-memory64-instance-limit` | Give each instance of a memory64 module a limit of its own (`NewWithWASIReserve`'s `reserveBytes`, or the length of the memory handed in): its accesses are compared with that limit, loaded from the instance, and it reserves only that much address space plus the guard. A shared memory, which never moves, is reserved at that limit at once and grows no further. Off by default: every instance then reserves the [limit of the module](security.md#memory-confinement) plus the guard, and accesses are compared with a constant. |

## Code generation

| Flag | Description |
|---|---|
| `-pure` | Emit Go bodies only: no assembly, no architecture build constraints. |
| `-dwarf-lines` | Place the generated code on the lines of the source the wasm was compiled from, so that panics, profiles and debuggers show those. The module must have DWARF line numbers. Implies `-pure`, and SIMD and memory64 code is slower than with that alone. See [Source lines](#source-lines). |
| `-f16-table` | Replace the reads of the module's f16->f32 lookup table (found from the module) with the conversion instruction. Only for a module whose table holds the IEEE conversion whenever it is read: the translator cannot know what memory holds at run time. |
| `-asm-overrides` | Path of an [assembly-override](asm-overrides.md) manifest. |

## Imports

The constructors take, for each module that the wasm imports from, the host's
implementation of an interface named after it (`EnvImports` for `env`). It has
a method for each function, and for each global and table that the module uses
(see [Shared tables](#shared-tables); an imported memory has none, see
[Linked memories](#linked-memories)). The constructor calls the method of a
global once: it returns the value of a constant, and the address of a variable,
which the host and other instances can read and write as well.

```go
type EnvImports interface {
	Log(m *Module, l0 int32)   // (import "env" "log" (func (param i32)))
	Limit(m *Module) int32     // (import "env" "limit" (global i32))
	Counter(m *Module) *int64  // (import "env" "counter" (global (mut i64)))
}
```

`NewFromSnapshot` asks for the globals again: a snapshot does not have the
values of imported variables. A fork has the constants of its parent and
copies of the variables, whatever the host returns for it. An `Inv_*` function
that ends with a trap sets the variables back to what they were, like the
module's own.

The offsets of data and element segments can be computed from imported globals,
as in position-independent modules. Every constructor copies such a data segment,
and the active ones after it, into the memory, also `NewWithMemory`;
`NewFromSnapshot` has them in its memory. `InstallDataSegments` leaves them out.

A module that starts threads cannot import a variable. The initial value of a
global or of an element cannot be a reference of an imported global.

## Function references

A `funcref` that an instance gives the host, as an argument, a result or the
value of a global, is an `any`: nil for the null reference, and for a function
of the instance a value with a method `Func`. That returns the function bound
to the instance, a Go func with the parameters and the results of the
WebAssembly function.

```go
f := m.Callback() // (func (export "callback") (result funcref))
add := f.(interface{ Func() any }).Func().(func(int32, int32) int32)
sum := add(1, 2)
```

A function is a new value each time it leaves its instance, so a comparison of
two values does not tell whether they are the same function.

The host can give such a value to any instance, of this module or of another
one that wasm2go translated, or a Go func of its own of that form, which it
gets back as it is. A call through a table calls either. Where a table can hold
them, the functions with such a call are Go code on every architecture, not
assembly.

A typed reference, such as `(ref null $type)`, cannot be a parameter or a
result of an import or an export, nor the value of an imported global.

## Shared tables

A table that an instance has together with the host, or with other instances,
is a pointer to a struct: its elements, and how many it can have. The type is
the same for every translated module. Every constructor asks the host for an
imported table, by a method of the interface, and an exported one that
`-entry-exports` names has an accessor. So an instance can have the table of
another one:

```go
type table = struct {
	Elems []any
	Max   uint32
}

type env struct{ table *table }

func (e env) Table(m *b.Module) *table { return e.table } // (import "env" "table" (table 1 funcref))

ma := a.New()                       // translated with -entry-exports table,...
mb := b.New(env{table: ma.Table()}) // (export "table" (table $table))
```

An element is an `any`: nil for the null reference, a value of the host in a
table of `externref`, and in one of `funcref` a function as above, of any
instance or of the host. What one side changes, the others see, `table.grow`
included. Only one goroutine at a time may use the instances that have a table
together, unless none of them changes it.

A constructor panics if the host's table has fewer elements than the module
declares, or can have more. It cannot tell that a table has another type of
elements or of indexes. `table.grow` fails if the table would have more than
`Max` elements, which the host sets for a table that it makes. A constructor
also puts the active element segments of the module into the table, as does
`NewFromSnapshot`. Threads and forks get tables of their own, copies in which
the functions of the instance are those of the new one.

A module that starts threads cannot import a table. One with active elements
in an imported table cannot fork.

## Linked memories

An instance of a module that imports a memory has one of its own, with the
limits of the import, like that of any other module. With the constructor
`NewWithLinkedMemory` it has the memory of another instance instead, of this
module or of another one that wasm2go translated: `LinkedMemory` returns that,
for a module whose exported memory `-entry-exports` names.

```go
ma := a.New()                                          // translated with -entry-exports memory,...
mb := b.NewWithLinkedMemory(env{}, ma.LinkedMemory())  // (import "env" "memory" (memory 1))
```

What one instance writes, the others see, and `memory.grow` and `GrowMemory` of
any of them grow the memory of all. The constructor copies the active data
segments of the module into the memory. The memory stays as long as one of the
instances does, but `ReleaseMemory` of the instance that made it releases it for
all, as `UnmapMemory` does for a memory that the host made. A fork gets a copy of
the memory for itself. Only one goroutine at a time may use the instances.

The constructor panics if the memory is smaller than the module declares, or can
be larger than the module's limit: the maximum that it declares, but at most
65534 pages for a 32-bit memory, or the minimum if that is more, and
`-memory64-max` for a memory64 without a maximum or with one above 2^47 bytes.
On a host with [reservations](security.md) a memory64 must also be one that can
grow as far as that limit, unless the module is translated with
`-memory64-instance-limit`: an instance made with `NewWithMemory` or
`NewWithWASIReserve` can have a lower limit than its module.

The memory of a module that starts threads cannot be linked, nor can a shared
memory (the threads proposal). Instances of one module can have a shared memory
together: see [Copy-on-write instances](memory-sharing.md#several-instances-on-one-shared-memory).

## Modules for dynamic linking

A module that a linker made with `-shared` uses a part of the memory and of the
table of another module. The host says where these parts begin, by the imports
`__memory_base` and `__table_base`. How large they have to be is in the module's
section `dylink.0`, and the package of a module with that section has it as
constants:

```go
const (
	DylinkMemorySize  = 184 // bytes
	DylinkMemoryAlign = 64  // __memory_base is a multiple of it
	DylinkTableSize   = 2   // elements
	DylinkTableAlign  = 1   // __table_base is a multiple of it
)
```

The host finds that much room in the memory, for instance with the allocator of
the module that has it, sets it to zero, and appends elements to the table:

```go
// ma is translated with -entry-exports memory,__indirect_function_table,aligned_alloc,...
at := ma.AlignedAlloc(side.DylinkMemoryAlign, side.DylinkMemorySize)
if at == 0 {
	panic("no room in the memory")
}
clear(ma.Memory()[at:][:side.DylinkMemorySize])
table := ma.IndirectFunctionTable()
for len(table.Elems)%side.DylinkTableAlign != 0 {
	table.Elems = append(table.Elems, nil)
}
e := env{main: ma, memory: at, table: int32(len(table.Elems))}
table.Elems = append(table.Elems, make([]any, side.DylinkTableSize)...)
ms := side.NewWithLinkedMemory(e, ma.LinkedMemory())
```

It also does the rest of the work of a dynamic linker: it gives the module the
functions and the variables that it imports, and calls
`__wasm_apply_data_relocs`, and then `__wasm_call_ctors` or `_initialize`, as far
as the module exports them.

## Shared tags

A tag that an instance has together with the host, or with other instances, is
the address of a variable whose type is a func with the operands as parameters.
Two tags are the same if their addresses are. An exported tag that
`-entry-exports` names has an accessor, and a module that imports tags has a
function `LinkTags` that takes them in the order of their imports, a tag that is
imported twice only once:

```go
ma := a.New()                                // translated with -entry-exports failure,...
mb := b.New(env{})                           // (import "env" "failure" (tag $failure (param i32)))
mb.LinkTags(ma.Failure())                    // (export "failure" (tag $failure))
mb.LinkTags(new(func(int32)))                // or a tag that the host makes
```

Until then, and for an argument that is nil, an imported tag is one of the
instance alone. Call `LinkTags` before any other function of the instance. The
`start` function of the module runs before it, in the constructor.

An exception that an instance does not catch leaves it as a panic with an
`*Exception` of its package, which has the tag and the operands. From the call
of `LinkTags` on, an instance catches the exceptions of the functions that it
imports, other than those of WASI, or calls through a table: those with one of
its tags, and with `catch_all` those with any other one. An instance of a module
that imports no tag, but exports one that `-entry-exports` names, does so from
the start. The exceptions can come from an instance of any other such module, or
from the host, which throws by a panic with an `*Exception`, or with any value
that has its method `WasmException`. An `exnref` that one such instance gives
another refers to the same exception there.

Any other instance does not catch what others throw: one whose host never calls
`LinkTags`, and one of a module that neither imports a tag nor exports one that
`-entry-exports` names. An uncaught exception of such a module is a panic with a
text, which no instance catches.

An instance keeps each tag of others whose exceptions it has caught. If such a
tag has more operands than any tag of the module, the instance also keeps the
ones that it has no place for, once for each different list of them. Each list
takes memory as long as the instance lives, and each of its exceptions from
others takes longer the more there are. So an instance should not catch many
different exceptions of that kind.

## Diagnostics

| Flag | Description |
|---|---|
| `-promotion-report` | Write the memory-promotion report (JSON) to this path, and a summary to stderr. |

## Source lines

With `-dwarf-lines`, a line directive before each statement names the place in
the source that its instruction was compiled from:

```
panic: wasm: integer divide by zero

goroutine 1 [running]:
...
example.com/proj/mymodule.fn1(0x1f5bf76501e0?, 0xf771e0a0?)
	/src/divide.c:9 +0x2e
```

The module needs DWARF line numbers: compile it with `-g`, and leave the debug
information in (`wasm-opt` drops it unless it is given `-g` too). The files
are named as the DWARF names them; `-ffile-prefix-map` of the C compiler
changes that. A statement that computes several instructions is on the line of
the last one. One that belongs to no instruction, or to one that the C compiler
gave no line, may be on its own line of the generated file. From the first
directive of a file on, that file is named by its import path, as with
`go build -trimpath` (`example.com/proj/mymodule/mymodule_pure.go`): the Go
compiler adds no directory to a name in a directive. A function that the C
compiler or wasm2go inlined has no frame of its own in a trace, only its
lines.

The directives make the generated source larger. The code compiled from it is
that of `-pure`, except that the translator does not merge memory accesses, nor
test several at once, nor merge the SIMD instructions of several statements,
since a statement has one line only. So SIMD code and memory64 loops are
slower, and `-f16-table` has no effect.

The Go compiler may still make one access of several to neighbouring
addresses, leave out a store that a later one hides or a load whose value is
not used, and load a value only where it is used. The trap of such an access
can then be missing, or be on the line of another instruction.
