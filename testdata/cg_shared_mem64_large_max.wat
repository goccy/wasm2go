;; A shared memory64 whose declared maximum (64 GiB) is more than an int
;; holds where int is 32 bits: its constructor sizes the memory from the
;; maximum, and must still compile and run there.
(module
  ;; A WASI import, so that the module has NewWithWASIReserve.
  (import "wasi_snapshot_preview1" "sched_yield" (func $yield (result i32)))
  (memory i64 1 1048576 shared)
  (func (export "yield") (result i32) (call $yield))
  (func (export "store8") (param i64 i32)
    (i32.atomic.store8 (local.get 0) (local.get 1)))
  (func (export "load8") (param i64) (result i32)
    (i32.atomic.load8_u (local.get 0))))
