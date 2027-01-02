# Performance

Generated code is native code built by the Go toolchain. Compared with
running the same module in a wasm runtime, two costs disappear:

- **Cold start**: no compilation of the module when the program starts.
- **Call overhead**: a call into the module is a Go function call.

## wasm2go vs wazero

One wasm module (a 13 MB SQL parser and analyzer), 22 SQL benchmark
queries, macOS on Apple Silicon, `go test -bench=. -benchtime=200ms`.

| Workload | wazero | wasm2go | Speedup |
|---|---:|---:|---:|
| One-time cold compile of the module | 4.67 s | **0.56 s** | **8.4×** |
| `select_constant` (trivial scalar) | 49.3 µs | **2.7 µs** | **18×** |
| `rank_dense_rank` (window) | 220 ms | **8.4 ms** | **26×** |
| `lag_lead` (window) | 229 ms | **10.0 ms** | **23×** |
| `json_extract_pipeline` | 878 ms | **10.8 ms** | **81×** |
| `q1_lineitem_pricing_summary` (TPC-H, scan) | **64.2 ms** | 68.2 ms | 0.94× |
| `q3_shipping_priority` (TPC-H, scan) | **33.9 s** | 37.3 s | 0.91× |

- Short queries: wasm2go wins by large factors, because the call
  boundary dominates in a runtime.
- Long scans: within 10% either way, because the inner loop dominates.
- Allocations drop too (`select_constant`: 76 → 41 allocs/op,
  2.2 KB → 1.3 KB).

## SIMD

`make benchmark` runs the kernels of one wasm module in wazero 1.12.0, in
wasmtime 45 (from Go) and translated: nine of image processing, which compute
with SIMD instructions, and ten that compute without them. Medians of six runs
of the nine on GitHub's runners, in µs:

| Kernel | wazero, amd64 | wasmtime, amd64 | wasm2go, amd64 | wazero, arm64 | wasmtime, arm64 | wasm2go, arm64 |
|---|---:|---:|---:|---:|---:|---:|
| `scale_rows` (a filter of eight taps, along the rows) | 1013 | 656 | **357** | 1472 | 995 | **814** |
| `scale_columns` (the same along the columns) | 1158 | 810 | **636** | 1042 | 1008 | **803** |
| `colors` (RGB to brightness and colour differences, with floats) | 1244 | 1036 | **837** | 1034 | 834 | **728** |
| `transform` (cosine transform of 8×8 blocks) | 370 | 262 | **250** | 445 | 330 | **301** |
| `quantize` | 212 | 140 | **136** | 286 | 214 | **207** |
| `search` (sums of absolute differences) | 1162 | 1058 | **914** | 1901 | 1271 | **649** |
| `hadamard` | 743 | 426 | **419** | 928 | 518 | **502** |
| `predict` (from the three neighbours of a pixel) | 1701 | 1942 | **1470** | 2393 | 2396 | **2034** |
| `blend` (two pictures by their alpha) | 433 | 241 | **216** | 573 | 392 | **295** |
| Geometric mean | 747 | 545 | **452** | 923 | 692 | **564** |

amd64: Intel Xeon Platinum 8573C; arm64: `ubuntu-24.04-arm`. What the
translator does for such functions is in
[Large modules](large-modules.md#assembly-bodies). The times of the ten kernels
without SIMD are in the summaries of the workflow "Benchmark". The mean that the
command prints is that of all 19.

## Build and lint time

See [Large modules](large-modules.md#assembly-bodies).
