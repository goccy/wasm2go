# wasm2go

**Compile WebAssembly into a plain Go package: no wasm runtime, no cgo, sandboxed by construction.**

`wasm2go` is an ahead-of-time compiler from a WebAssembly binary to Go
source. A C, C++ or Rust codebase as large as CPython, SpiderMonkey
or llama.cpp becomes a package you `go get`: it cross-compiles wherever
Go does, starts without compiling anything, and can touch nothing of
the host that you did not hand it.

```mermaid
flowchart LR
    S["C / C++ / Rust"] -->|"wasi-sdk etc."| W["module.wasm"]
    W --> T(["wasm2go"])
    T --> G["Go package<br/>Go + amd64/arm64 assembly"]
    G -->|"go build"| B["one static binary"]
```

## Features

| Feature | What you get |
|---|---|
| **[Sandboxed memory](docs/security.md#memory-confinement)** | Linear memory lives in a guarded address-space reservation. An out-of-bounds access traps and never reaches host memory, with **zero per-access checks** for wasm32. (64-bit Linux and macOS; [not yet safe on Windows](docs/security.md#memory-confinement)) |
| **[Deny-by-default host access](docs/security.md#host-access)** | The guest starts with no files, no network, no environment and no process spawn. Each capability is one field you set. |
| **[Deterministic CPU limits](docs/security.md#cpu-limits)** | A step budget stops a runaway guest after an exact amount of work; `Interrupt()` stops it from any goroutine. |
| **[Copy-on-write instances](docs/memory-sharing.md)** | Snapshot an initialized instance once; every new instance maps it copy-on-write and re-runs nothing. An order of magnitude more instances fit in the same memory. |
| **[Builds at any size](docs/large-modules.md)** | Modules of tens of megabytes are split into a chain of packages automatically, which bounds the Go compiler's peak memory. Dead functions are dropped. |
| **[Fast `go build` and `golangci-lint`](docs/large-modules.md#assembly-bodies)** | On arm64 and amd64, function bodies ship as assembly precompiled by the Go compiler itself, so tools do not parse millions of lines: lint **36.5 s → 3.3 s**. |
| **[Native speed, instant start](docs/performance.md)** | No engine compiles the module at start-up, and a call into it is a Go function call: up to **81×** faster than a wasm runtime on short calls. |
| **[POSIX-grade WASI](docs/wasi.md)** | A native WASI preview1 runtime is generated with the module: files, sockets, `fork`/`exec`, signals and threads. It builds for every `GOOS` but plan9. |
| **Modern WebAssembly** | SIMD and relaxed SIMD, threads and atomics, exception handling, memory64, bulk memory. |
| **No dependencies** | Generated code imports only the Go standard library. |

## Motivation

Go has no good way to embed a large native library: cgo gives up
cross-compilation and static binaries, and a wasm runtime makes every
process compile and host the module. wasm2go moves that work to
generation time, so what ships is just Go.

| | Wasm runtime in Go (e.g. wazero) | wasm2go |
|---|---|---|
| Start-up | compiles the module in every process: 4.67 s for a 13 MB module | no compile step: 0.56 s for the same module |
| Calling the module | crosses a host/guest boundary | a Go function call |
| Native code | compiler on amd64 and arm64, interpreter elsewhere | every `GOARCH` Go supports |
| Unused code | the whole module is loaded | dropped at generation time and by the Go linker |
| Many instances | each pays for its own memory | [copy-on-write](docs/memory-sharing.md) from one image |
| Stopping a guest | context cancellation closes the module | [deterministic step budget](docs/security.md#cpu-limits) and `Interrupt()` |
| memory64 | not supported by wazero | supported and bounded |
| Profiling and stack traces | guest code is generated at run time, outside Go's symbol table | guest functions are Go symbols, visible to `pprof` |
| Loading a module at run time | **yes** | no: the module is fixed at build time |

Use a wasm runtime when modules arrive at run time. Use wasm2go when
the module is part of your program.

## Built with wasm2go

| Project | What it is |
|---|---|
| [go-python](https://github.com/goccy/go-python) | CPython in pure Go |
| [go-perl](https://github.com/goccy/go-perl) | Perl 5 in pure Go |
| [go-spidermonkey](https://github.com/goccy/go-spidermonkey) | SpiderMonkey (JavaScript) in pure Go |
| [go-llama](https://github.com/goccy/go-llama) | llama.cpp in pure Go |
| [go-googlesql](https://github.com/goccy/go-googlesql) | GoogleSQL parser and analyzer |

## Related projects

[ncruces/wasm2go](https://github.com/ncruces/wasm2go) is the other
wasm-to-Go translator in active use. It targets small, trusted C
libraries and emits one pure-Go file. This project targets whole
language runtimes and untrusted guests.

| | goccy/wasm2go | ncruces/wasm2go |
|---|:---:|:---:|
| Out-of-bounds protection | guard pages, no per-access check (wasm32) | Go slice bounds check on every access |
| Memory never moves on `memory.grow` | ✅ | ❌ |
| CPU limit / interruption | ✅ step budget, `Interrupt()` | ❌ |
| WASI | ✅ generated, deny-by-default, sockets, `fork`/`exec`, signals | ❌ bring your own host |
| Copy-on-write snapshots and forks | ✅ | ❌ |
| Large modules | ✅ automatic package chain | single file |
| Dead-code elimination | ✅ | ❌ |
| Precompiled assembly (amd64, arm64) | ✅ | ❌ pure Go only |
| SIMD | ✅ | ❌ |
| Exception handling | ✅ | ❌ |
| Threads and atomics | ✅ | ✅ with `-unsafe` |
| memory64 | ✅ | ✅ |
| Library API | ✅ `transpile` package | CLI only |
| Output without `unsafe` | ❌ | ✅ by default |

As of December 2026 (ncruces/wasm2go v0.4.24).

## Install

```sh
go install github.com/goccy/wasm2go/cmd/wasm2go@latest
```

Prebuilt binaries are on the
[releases page](https://github.com/goccy/wasm2go/releases).

## Usage

**1. Translate**

```sh
# small module: one file
wasm2go -i module.wasm -o mymodule/module.go -pkg mymodule

# large module (over 1 MiB of code): a directory of packages
wasm2go -i module.wasm -out-dir mymodule -pkg mymodule
```

**2. Call it from Go**

```go
m := mymodule.New()      // zero configuration: the guest gets nothing of the host
result := m.Add(1, 2)    // every wasm export is a method
```

**3. Grant only what the guest needs**

```go
fsys, err := mymodule.HostFS("/srv/data") // confined to this directory
if err != nil {
	return err
}
defer fsys.Close()
m := mymodule.NewWithWASI(mymodule.NewWASI(mymodule.WASIConfig{
	Args:   []string{"prog"},
	Stdout: os.Stdout,
	FS:     fsys,
}))
```

All flags: [docs/cli.md](docs/cli.md).

The generated code runs on big-endian CPUs (`mips`, `mips64`, `ppc64` and
`s390x`) as well, except for the SIMD and atomic instructions that access the
memory, and loads whose value goes into a SIMD instruction: they still use the
byte order of the CPU, which gives wrong results there.

### As a library

```go
package main

import (
	"os"

	"github.com/goccy/wasm2go/transpile"
)

func main() {
	in, _ := os.Open("module.wasm")
	defer in.Close()
	out, _ := os.Create("module.go")
	defer out.Close()

	if _, err := transpile.Transpile(in, out, transpile.Options{
		Package:          "mymodule",
		OutputImportPath: "example.com/myproj/mymodule",
	}); err != nil {
		panic(err)
	}
}
```

`transpile.Options` mirrors the CLI flags.

## Documentation

| Page | Covers |
|---|---|
| [Security model](docs/security.md) | memory confinement, host access, CPU limits |
| [Copy-on-write instances](docs/memory-sharing.md) | shared images, snapshots, forks |
| [Large modules](docs/large-modules.md) | package chain, dead-code elimination, assembly bodies |
| [WASI runtime](docs/wasi.md) | `WASIConfig` reference |
| [Performance](docs/performance.md) | benchmarks and their conditions |
| [Command-line reference](docs/cli.md) | every flag |
| [Assembly overrides](docs/asm-overrides.md) | supplying hand-written assembly for an export |
| [Rules for assembly](docs/assembly.md) | when wasm2go itself may write assembly |

## Development

```sh
make install/wat2wasm  # install the wat2wasm CLI the test suite needs
make build             # build the CLI into ./bin
make test              # run the test suite
make test-race         # run the tests of concurrent code with the race detector
make test-cover        # run with coverage and enforce the threshold
make test-spec         # run the WebAssembly specification test suite
make lint              # run golangci-lint as linux and as darwin
```

## License

MIT — see [LICENSE](LICENSE).
