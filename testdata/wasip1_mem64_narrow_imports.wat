;; wasip1_mem64_narrow_imports.wat — a memory64 module whose
;; wasi_snapshot_preview1 imports keep preview 1's wasm32 signatures (i32
;; pointers and sizes) and record layouts, as a guest does whose own code
;; speaks the wasm32 ABI over a 64-bit memory. sched_yield has no
;; parameters, the same signature in both ABIs.
;;
;; hello writes "hello\n" to stdout through fd_write with a wasm32 iovec
;; (two u32s) and returns what fd_write returned, the byte count it wrote
;; back (a u32), and 1 if fd_write wrote past that u32 (over the marker
;; the four bytes after it hold): (past << 16) | (count << 8) | errno.
(module
  (import "wasi_snapshot_preview1" "fd_write"
    (func $fd_write (param i32 i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "sched_yield"
    (func $sched_yield (result i32)))
  (memory i64 1)
  (data (i64.const 16) "hello\n")
  (func (export "hello") (result i32)
    (local $rc i32)
    ;; iovec at 0: buf = 16, len = 6 (u32 each)
    (i32.store (i64.const 0) (i32.const 16))
    (i32.store (i64.const 4) (i32.const 6))
    ;; nwritten at 32, set to a marker first
    (i64.store (i64.const 32) (i64.const -1))
    (local.set $rc (call $fd_write (i32.const 1) (i32.const 0) (i32.const 1) (i32.const 32)))
    (drop (call $sched_yield))
    (i32.or
      (i32.or
        (i32.shl (i32.ne (i32.load (i64.const 36)) (i32.const -1)) (i32.const 16))
        (i32.shl (i32.load (i64.const 32)) (i32.const 8)))
      (local.get $rc))))
