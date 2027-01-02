# Large modules

A wasm build of a language runtime holds tens of megabytes of code. A
naive translation produces one Go package that the Go compiler cannot
build in reasonable time or memory, and that every linter has to parse.
wasm2go shapes its output so that the module builds, and so that tools
stay fast. All of it is automatic; there is no option to tune.

| Problem | What wasm2go does |
|---|---|
| The compiler's peak memory grows with package size | [splits the module into a chain of packages](#package-chain) |
| A split forbids import cycles between mutually calling functions | [wires cross-package calls with `//go:linkname`](#package-chain) |
| The compiler keeps line numbers in 20 bits | splits function bodies into files of at most 2^19 lines |
| Unused code is still compiled | [drops unreachable functions](#dead-code-elimination) |
| `go build` and linters parse every function body | [ships function bodies as assembly on amd64 and arm64](#assembly-bodies) |
| Deeply nested control flow overflows `go/parser` | falls back to `goto` form past a nesting cap |
| Structured Go needs a copy of a block that several paths join at | writes such a function in `goto` form, each block once |
| A memory64 bounds check at every access multiplies the code | writes each check as one condition, leaves out those an earlier one implies, and keeps one trap stub per function in the assembly |
| An assembly line per instruction costs two bytes of the binary's line table | joins a function's instructions on lines |
| Assembly repeats the same instructions and operands over and over | names them by macros with short names, where that is shorter; the machine code is the same |
| Data segments bloat the source | stores them in an embedded `data.bin` |

## Package chain

A module whose function bodies exceed 1 MiB is written as several
packages (pass `-out-dir`):

```
<out-dir>/
├── <pkg>.go     New(), exports
├── base/        Module struct, helpers, WASI runtime
├── p0/          function bodies, chunk 0
├── p1/          function bodies, chunk 1
└── ...
```

- `<pkg>.go` is called `module.go` if Go gives that name a meaning, as it does
  to `x_test.go` and `x_linux.go`, or if another file has it.
- A chunk holds at most 64 KiB of wasm function bodies (a single larger
  function gets a chunk of its own): the chunk's size bounds the memory
  its compilation takes, which a 32-bit host's pure-Go build feels most.
- Mutually recursive functions stay in one chunk while they fit in it;
  a larger group is packed function by function. The rest are packed to
  balance chunk sizes.
- Cross-chunk calls are `//go:linkname` declarations, so chunks do not
  need to form a call-graph DAG.
- Each chunk blank-imports the previous one. The Go toolchain therefore
  compiles them in series, which bounds peak compiler memory to one
  chunk regardless of the module's size.

## Dead-code elimination

- Functions unreachable from the roots are not emitted.
- Roots are every export by default; `-entry-exports a,b` narrows them
  (`NONE` for none), and also limits the per-export wrappers.
- `-bulk-export-prefix` emits matching exports as standalone functions,
  so the Go linker drops the ones a program does not call.
- `-keep-dead-funcs` turns the elimination off.

## Assembly bodies

On `arm64` and `amd64` (at every `GOAMD64`) function bodies are Go
assembly, not Go source. A memory64 module's are only on Linux, macOS and
Windows: elsewhere its accesses take another [bounds check](security.md),
which the Go bodies hold.

1. wasm2go compiles the generated Go with the Go compiler **at
   generation time**.
2. It captures the compiler's own output and rewrites it into `.s`
   files.
3. The Go bodies remain, behind a build constraint, as the fallback for
   every other target.

Tools that work on Go source then see only declarations:

| Tool, on one package of a CPython build (arm64) | Go bodies | Assembly bodies |
|---|---:|---:|
| `golangci-lint` | 36.5 s | **3.3 s** |
| `go build`, cold cache | 14.3 s | **8.1 s** |

A function the rewrite cannot carry keeps its Go body, one function at
a time. So does one without loops and SIMD that is only called through a
table and calls no function of the module directly, such as a comparison
for a sort: a call through a table passes arguments in registers,
which assembly takes from the stack. `-pure` emits Go bodies only, for every
target.

Go has no vector type, so the compiler's output for a function that uses
SIMD moves each vector between integer and vector registers. wasm2go
writes the assembly of such a function itself, with the vectors in vector
registers (on `amd64` for CPUs with AVX). What takes more than a few
instructions, such as a call through a table or `memory.grow`, is a Go
function that the assembly calls. These still get the compiler's output:

- functions with reference-typed values or more than 700 bytes of
  parameters and results, and those that call one;
- functions that call each other in a cycle of tail calls, and those that
  such a cycle may reach through a table;
- functions that wait for another thread in a loop;
- all functions with `-step-budget`, and those of a module with a 64-bit
  memory with `-memory64-instance-limit`.

The assembly runs on every CPU of its architecture. What only some have
is tested at run time: a function that uses SIMD holds a body per level
(on `amd64`: AVX2, AVX, neither), and its entry jumps to the one the CPU
can run.
