;; 8-bit dot products of vectors held in locals: both sources die at the
;; product, which on arm64 needs a register for a permutation as well. The
;; second function keeps the first product alive while it makes another.
(module
  (memory (export "memory") 1)
  (func (export "seed8") (param $p i32) (param $v i32)
    (i32.store8 (local.get $p) (local.get $v)))
  (func $sum (param $v v128) (result i32)
    (i32.add
      (i32.add
        (i32x4.extract_lane 0 (local.get $v))
        (i32.mul (i32x4.extract_lane 1 (local.get $v)) (i32.const 3)))
      (i32.add
        (i32.mul (i32x4.extract_lane 2 (local.get $v)) (i32.const 5))
        (i32.mul (i32x4.extract_lane 3 (local.get $v)) (i32.const 7)))))
  (func (export "dot1") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $t v128) (local $u v128) (local $a v128)
    (loop $l
      (local.set $t (v128.load (local.get $p)))
      (local.set $u (v128.load (local.get $q)))
      (local.set $a (i32x4.add (local.get $a) (i32x4.add
        (i32x4.dot_i16x8_s
          (i16x8.extend_low_i8x16_s (local.get $t)) (i16x8.extend_low_i8x16_s (local.get $u)))
        (i32x4.dot_i16x8_s
          (i16x8.extend_high_i8x16_s (local.get $t)) (i16x8.extend_high_i8x16_s (local.get $u))))))
      (local.set $p (i32.add (local.get $p) (i32.const 1)))
      (local.set $q (i32.add (local.get $q) (i32.const 1)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (call $sum (local.get $a)))
  (func (export "dot2") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $t v128) (local $u v128) (local $a v128) (local $b v128)
    (loop $l
      (local.set $t (v128.load (local.get $p)))
      (local.set $u (v128.load (local.get $q)))
      (local.set $a (i32x4.add (local.get $a) (i32x4.add
        (i32x4.dot_i16x8_s
          (i16x8.extend_low_i8x16_s (local.get $t)) (i16x8.extend_low_i8x16_s (local.get $u)))
        (i32x4.dot_i16x8_s
          (i16x8.extend_high_i8x16_s (local.get $t)) (i16x8.extend_high_i8x16_s (local.get $u))))))
      (local.set $t (v128.load offset=2 (local.get $p)))
      (local.set $u (v128.load offset=5 (local.get $q)))
      (local.set $b (i32x4.add (local.get $b) (i32x4.add
        (i32x4.dot_i16x8_s
          (i16x8.extend_low_i8x16_s (local.get $t)) (i16x8.extend_low_i8x16_s (local.get $u)))
        (i32x4.dot_i16x8_s
          (i16x8.extend_high_i8x16_s (local.get $t)) (i16x8.extend_high_i8x16_s (local.get $u))))))
      (local.set $p (i32.add (local.get $p) (i32.const 1)))
      (local.set $q (i32.add (local.get $q) (i32.const 1)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (call $sum (i32x4.sub (local.get $a) (local.get $b))))
)
