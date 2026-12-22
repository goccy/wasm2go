;; A memory64 shared memory that the host runs more than one instance on
;; (JoinAgent): the waits and notifies of one instance reach the other, a
;; sub-word atomic store of one does not undo the other's on the same word,
;; and each instance has its own globals.
(module
  ;; A WASI import, so that the module has NewWithWASIReserve, which sizes
  ;; its memory's reservation (-memory64-instance-limit).
  (import "wasi_snapshot_preview1" "sched_yield" (func $yield (result i32)))
  (memory i64 2 16 shared)
  (func (export "yield") (result i32) (call $yield))
  (global $g (mut i32) (i32.const 0))
  (func (export "set_g") (param i32) (global.set $g (local.get 0)))
  (func (export "get_g") (result i32) (global.get $g))
  (func (export "wait32") (param i64 i32 i64) (result i32)
    (memory.atomic.wait32 (local.get 0) (local.get 1) (local.get 2)))
  (func (export "notify") (param i64 i32) (result i32)
    (memory.atomic.notify (local.get 0) (local.get 1)))
  (func (export "store8") (param i64 i32)
    (i32.atomic.store8 (local.get 0) (local.get 1)))
  (func (export "load32") (param i64) (result i32)
    (i32.atomic.load (local.get 0))))
