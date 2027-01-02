;; byte_order.wat — every load and store of several bytes, and the flag word that
;; the host raises when a signal is posted, at 16.
(module
  (import "wasip1_posix_extension" "proc_signal_register"
    (func $proc_signal_register (param i32) (result i32)))
  (memory (export "memory") 1)
  (data (i32.const 0) "\01\02\03\04\05\06\07\08\81\80\83\84")

  (func (export "load16") (param i32) (result i32 i32 i64 i64)
    (i32.load16_u (local.get 0))
    (i32.load16_s offset=8 (local.get 0))
    (i64.load16_u (local.get 0))
    (i64.load16_s offset=8 (local.get 0)))

  (func (export "load32") (param i32) (result i32 i64 i64 f32)
    (i32.load (local.get 0))
    (i64.load32_u (local.get 0))
    (i64.load32_s offset=8 (local.get 0))
    (f32.load (local.get 0)))

  (func (export "load64") (param i32) (result i64 f64)
    (i64.load (local.get 0))
    (f64.load (local.get 0)))

  (func (export "byte") (param i32) (result i32)
    (i32.load8_u (local.get 0)))

  (func (export "store") (param i32 i64 f32 f64)
    (i32.store (i32.const 32) (local.get 0))
    (i32.store16 (i32.const 36) (local.get 0))
    (i64.store (i32.const 40) (local.get 1))
    (i64.store32 (i32.const 48) (local.get 1))
    (i64.store16 (i32.const 52) (local.get 1))
    (f32.store (i32.const 56) (local.get 2))
    (f64.store (i32.const 64) (local.get 3))
    (i32.store (i32.const 72) (i32.const -2))
    (i64.store (i32.const 80) (i64.const -2))
    (i32.store (i32.const 88) (i32.const 0)))

  (func (export "register") (result i32)
    (call $proc_signal_register (i32.const 16))))
