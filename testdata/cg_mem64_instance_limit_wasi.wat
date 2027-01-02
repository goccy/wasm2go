;; A memory64 memory with a maximum of 64 GiB in a module that imports
;; WASI, so that its constructor is NewWithWASIReserve, for the
;; instance-limit test (TestMem64InstanceLimitFromReserve).
(module
  (import "wasi_snapshot_preview1" "sched_yield" (func $yield (result i32)))
  (memory (export "memory") i64 1 0x100000)
  (func (export "yield") (result i32) (call $yield))
  (func (export "load8") (param i64) (result i32)
    (i32.load8_u (local.get 0)))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))
