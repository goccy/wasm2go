;; A module that calls WASI and has no memory. The call without a pointer
;; succeeds (0), each of the six with a pointer fails with EFAULT (21).
(module
  (import "wasi_snapshot_preview1" "sched_yield" (func $yield (result i32)))
  (import "wasi_snapshot_preview1" "random_get" (func $random (param i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "args_sizes_get" (func $args (param i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "environ_sizes_get" (func $environ (param i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "clock_time_get" (func $clock (param i32 i64 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
  (func (export "run") (result i32)
    (i32.mul (call $yield) (i32.const 1000))
    (i32.add (call $random (i32.const 0) (i32.const 1)))
    (i32.add (call $args (i32.const 0) (i32.const 4)))
    (i32.add (call $environ (i32.const 65536) (i32.const 65540)))
    (i32.add (call $clock (i32.const 0) (i64.const 0) (i32.const 2147483640)))
    (i32.add (call $write (i32.const 1) (i32.const -16) (i32.const 1) (i32.const 1073741824)))
    (i32.add (call $read (i32.const 0) (i32.const 65536) (i32.const 1) (i32.const 65544)))))
