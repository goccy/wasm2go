;; A function with a jump table, SIMD ops and an 8-bit dot product (which the
;; amd64 and arm64 backends fuse into a feature-gated instruction): every CPU
;; level's body of it has a jump table of its own.
(module
  (memory (export "memory") 1)
  (data (i32.const 0) "\01\fe\03\fc\05\fa\07\f8\09\f6\0b\f4\0d\f2\0f\f0")
  (data (i32.const 16) "\80\7f\81\7e\02\03\05\07\0b\0d\11\13\17\1d\1f\25")
  (func (export "step") (param $op i32) (param $a i32) (param $b i32) (result i32)
    (local $x v128) (local $y v128) (local $r v128)
    (local.set $x (v128.load (local.get $a)))
    (local.set $y (v128.load (local.get $b)))
    (block $done
      (block $d (block $c9 (block $c8 (block $c7 (block $c6 (block $c5
      (block $c4 (block $c3 (block $c2 (block $c1 (block $c0
        (br_table $c0 $c1 $c2 $c3 $c4 $c5 $c6 $c7 $c8 $c9 $d (local.get $op)))
        ;; 0: the 8-bit dot product
        (local.set $r (i32x4.add
          (i32x4.dot_i16x8_s
            (i16x8.extend_low_i8x16_s (local.get $x))
            (i16x8.extend_low_i8x16_s (local.get $y)))
          (i32x4.dot_i16x8_s
            (i16x8.extend_high_i8x16_s (local.get $x))
            (i16x8.extend_high_i8x16_s (local.get $y)))))
        (br $done))
        (local.set $r (i8x16.add (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i16x8.mul (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i32x4.max_s (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i8x16.swizzle (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i64x2.gt_s (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i8x16.popcnt (v128.xor (local.get $x) (local.get $y))))
        (br $done))
        (local.set $r (i32x4.trunc_sat_f32x4_u (f32x4.convert_i32x4_s (local.get $x))))
        (br $done))
        (local.set $r (i8x16.avgr_u (local.get $x) (local.get $y)))
        (br $done))
        (local.set $r (i32x4.splat (i8x16.bitmask (i8x16.lt_u (local.get $x) (local.get $y)))))
        (br $done))
      (local.set $r (v128.not (local.get $x))))
    ;; every lane counts, at a weight of its own
    (i32.add
      (i32.add
        (i32x4.extract_lane 0 (local.get $r))
        (i32.mul (i32x4.extract_lane 1 (local.get $r)) (i32.const 3)))
      (i32.add
        (i32.mul (i32x4.extract_lane 2 (local.get $r)) (i32.const 5))
        (i32.mul (i32x4.extract_lane 3 (local.get $r)) (i32.const 7)))))
)
