;; A memory64 module that forks (wasip1_posix_extension), for the
;; instance-limit test of a fork child (TestMem64InstanceLimitOfAForkChild):
;; run forks and waits for the child; the other exports are called on the
;; child by the test's Forker.
(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i64) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i64) (result i32)))
  (memory (export "memory") i64 1 16)
  (func (export "run") (result i32)
    (local $rc i32)
    (local.set $rc (call $fork (i64.const 8)))
    (if (i32.ne (local.get $rc) (i32.const 0)) (then (return (local.get $rc))))
    (local.set $rc (call $wait (i32.load (i64.const 8)) (i32.const 0) (i64.const 16)))
    (if (i32.ne (local.get $rc) (i32.const 0)) (then (return (local.get $rc))))
    (i32.load (i64.const 16)))
  (func (export "load8Far") (param i64) (result i32)
    (i32.load8_u offset=4294967296 (local.get 0)))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0)))
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (i32.const 0)))
