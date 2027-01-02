;; cg_simd_m64_addresses.wat — vector functions of a memory64 in which only the type
;; of an address says that it has 64 bits.
(module
  (memory i64 0x10006 0x30000)
  ;; Each stores a + a*b to the four lanes at 1024, a and b being the f32 at two
  ;; constant addresses, below and above 4 GiB. The bounds of a imply those of
  ;; b, so no check parts the load of b from the vector instructions.
  (func (export "near") (local $a v128)
    (local.set $a (f32x4.splat (f32.load (i64.const 0x10020))))
    (v128.store (i64.const 1024)
      (f32x4.add (local.get $a)
        (f32x4.mul (local.get $a) (f32x4.splat (f32.load (i64.const 0x10010)))))))
  (func (export "far") (local $a v128)
    (local.set $a (f32x4.splat (f32.load (i64.const 0x100000020))))
    (v128.store (i64.const 1024)
      (f32x4.add (local.get $a)
        (f32x4.mul (local.get $a) (f32x4.splat (f32.load (i64.const 0x100000010)))))))
  ;; The same at two offsets from $p.
  (func (export "offsets") (param $p i64) (local $a v128)
    (local.set $a (f32x4.splat (f32.load offset=32 (local.get $p))))
    (v128.store (i64.const 1024)
      (f32x4.add (local.get $a)
        (f32x4.mul (local.get $a) (f32x4.splat (f32.load offset=16 (local.get $p)))))))
  ;; These two have the same vector instructions, of which no one accesses the
  ;; memory. The load of the second one cannot become a part of them, as the product
  ;; with $x does not.
  (func (export "plain") (param $x f32) (param $y f32) (param $n i32) (result f32)
    (local $a v128) (local $b v128)
    (local.set $a (f32x4.splat (local.get $x)))
    (local.set $b
      (f32x4.add (i32x4.shl (local.get $a) (local.get $n))
        (f32x4.mul (local.get $a) (f32x4.splat (local.get $y)))))
    (f32.add (f32x4.extract_lane 0 (local.get $b)) (f32x4.extract_lane 1 (local.get $b))))
  (func (export "scaled") (param $p i64) (param $x f32) (param $n i32) (result f32)
    (local $a v128) (local $b v128)
    (local.set $a (f32x4.splat (f32.load offset=16 (local.get $p))))
    (local.set $b
      (f32x4.add (i32x4.shl (local.get $a) (local.get $n))
        (f32x4.mul (local.get $a)
          (f32x4.splat (f32.mul (f32.load (local.get $p)) (local.get $x))))))
    (f32.add (f32x4.extract_lane 0 (local.get $b)) (f32x4.extract_lane 1 (local.get $b))))
  (func (export "set") (param $p i64) (param $x f32)
    (f32.store (local.get $p) (local.get $x)))
  (func (export "get") (param $p i64) (result f32)
    (f32.load (local.get $p))))
