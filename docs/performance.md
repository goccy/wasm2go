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

## Build and lint time

See [Large modules](large-modules.md#assembly-bodies).
