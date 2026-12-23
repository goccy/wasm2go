;; SIMD values the module computes and never uses, inside a run of ops the
;; translator fuses: a sum with a load of its own, and a constant shuffle.
(module
  (memory (export "memory") 1)
  (data (i32.const 0) "\01\fe\03\fc\05\fa\07\f8\09\f6\0b\f4\0d\f2\0f\f0")
  (func (export "abs") (param $x i32) (result i32)
    (local $a v128) (local $b v128)
    (local.set $a (v128.load (local.get $x)))
    (local.set $b (i32x4.add (local.get $a) (v128.load offset=16 (local.get $x))))
    (local.set $b (i8x16.shuffle 0 17 2 19 4 21 6 23 8 25 10 27 12 29 14 31
      (local.get $a) (v128.load offset=32 (local.get $x))))
    (v128.store (i32.const 64) (i8x16.abs (local.get $a)))
    (i32.add (i32.load (i32.const 64)) (i32.load (i32.const 76))))
)
