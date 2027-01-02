;; A memory64 memory with a maximum of 64 GiB, for the instance-limit test
;; (TestMem64InstanceLimit): loads at run-time addresses, at a constant
;; address and with a static offset past the guard (4 GiB + 64 KiB), which
;; reach 1 MiB plus the guard into the memory, and memory.grow.
(module
  (memory (export "memory") i64 1 0x100000)
  (func (export "load8") (param i64) (result i32)
    (i32.load8_u (local.get 0)))
  (func (export "load8Const") (result i32)
    (i32.load8_u (i64.const 4296081408)))
  (func (export "load8Far") (param i64) (result i32)
    (i32.load8_u offset=4295032832 (local.get 0)))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))
