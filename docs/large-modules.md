# Large modules

A wasm build of a language runtime holds tens of megabytes of code. A
naive translation produces one Go package that the Go compiler cannot
build in reasonable time or memory, and that every linter has to parse.
wasm2go shapes its output so that the module builds, and so that tools
stay fast. All of it is automatic. The one option is the compression
of the data segments.

| Problem | What wasm2go does |
|---|---|
| The compiler's peak memory grows with package size | [splits the module into a chain of packages](#package-chain) |
| A split forbids import cycles between mutually calling functions | [wires cross-package calls with `//go:linkname`](#package-chain) |
| The compiler keeps line numbers in 20 bits | splits function bodies into files of at most 2^19 lines |
| Unused code is still compiled | [drops unreachable functions](#dead-code-elimination) |
| `go build` and linters parse every function body | [ships function bodies as assembly on amd64 and arm64](#assembly-bodies) |
| Deeply nested control flow overflows `go/parser` | falls back to `goto` form past a nesting cap |
| Data segments bloat the source | stores them in an embedded `data.bin`, [compressed](#compressed-data) on request |

## Compressed data

`-compress-data` stores the data segments compressed with the standard
library's `compress/flate`, in `data.bin.flate` in place of `data.bin`.
The binary is smaller, and each instance spends the time to inflate
the segments when it starts.

| Module | `data.bin` | `data.bin.flate` | Stripped binary | `New` |
|---|---:|---:|---:|---:|
| CPython 3.14 | 2.9 MB | 1.2 MB | 26.5 → 24.9 MB | 0.7 → 11 ms |
| Perl 5 | 7.3 MB | 2.2 MB | 23.7 → 18.8 MB | 1.3 → 16 ms |

The binaries above hold the module and a program that creates one
instance, built with `-pure` on linux/amd64.

- `New` and `InstallDataSegments` inflate the active segments straight
  into linear memory. No other copy of them stays in the process.
- The passive segments, which `memory.init` reads, are inflated once
  per process into a slice on the heap that every instance shares.
- `NewWithMemory` and `NewFromSnapshot` inflate no active segment, as
  they copy none: the memory they take holds them already.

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

- Mutually recursive functions stay in one chunk; the rest are packed
  to balance chunk sizes.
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

On `arm64` and `amd64` (`GOAMD64=v2` or later) function bodies are Go
assembly, not Go source:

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
a time. `-pure` emits Go bodies only, for every target.
