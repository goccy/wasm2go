;; A memory64 memory with a maximum of 1 MiB, its limit (TestMem64Limit, and
;; TestMem64InstanceLimitOfALongerMemory): loads at run-time addresses, and
;; with a static offset past the guard (4 GiB + 64 KiB), and memory.grow.
(module
  (memory (export "memory") i64 1 16)
  (func (export "load8") (param i64) (result i32)
    (i32.load8_u (local.get 0)))
  (func (export "load8Far") (param i64) (result i32)
    (i32.load8_u offset=4295032832 (local.get 0)))
  (func (export "size") (result i64) (memory.size))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))
