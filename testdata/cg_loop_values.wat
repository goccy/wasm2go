;; cg_loop_values.wat — vector loops with values that are read after the loop,
;; or that the variables of the loop take from each other.
(module
  (type $loop (func (param i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1 1)
  (table funcref (elem $old_pointer $old_counter $old_vector $walked $swap $shift))
  (func (export "fill") (local $a i32)
    (loop $l
      (i32.store (local.get $a) (i32.add (i32.mul (local.get $a) (i32.const 0x01010101)) (i32.const 1)))
      (br_if $l (i32.lt_u (local.tee $a (i32.add (local.get $a) (i32.const 4))) (i32.const 65536)))))
  (func (export "run") (param $f i32) (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (call_indirect (type $loop) (local.get $p) (local.get $q) (local.get $s) (local.get $i) (local.get $n) (local.get $f)))

  ;; The pointer of the last iteration.
  (func $old_pointer (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $old i32)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $old (local.get $p))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $old))))
  ;; Its counter.
  (func $old_counter (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $old i32)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $old (local.get $n))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $old))))
  ;; The vector of the iteration before it, and its own.
  (func $old_vector (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $old v128) (local $cur v128)
    (loop $l
      (local.set $old (local.get $cur))
      (local.set $cur (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p))))
      (local.set $acc (i32x4.add (local.get $acc) (local.get $cur)))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (i32x4.add (local.get $cur)
      (i32x4.add (local.get $acc) (i32x4.mul (local.get $old) (i32x4.splat (i32.const 5)))))))
  ;; How far the pointer went from a start that the loop does not change.
  (func $walked (export "walked") (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (local.set $s (local.get $p))
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (i32.sub (i32.add (local.get $p) (i32.const 7)) (local.get $s)))))
  ;; Two pointers that take each other's value.
  (func $swap (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $t i32)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.mul (local.get $acc) (i32x4.splat (i32.const 3))) (v128.load (local.get $p))))
      (local.set $t (local.get $p))
      (local.set $p (local.get $q))
      (local.set $q (local.get $t))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; Variables that each take the value of the next one.
  (func $shift (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (v128.load (local.get $p))))
      (local.set $acc (i32x4.add (i32x4.mul (local.get $acc) (i32x4.splat (i32.const 5))) (i32x4.splat (local.get $q))))
      (local.set $q (local.get $s))
      (local.set $s (local.get $i))
      (local.set $i (local.get $n))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (i32.add (i32.mul (local.get $q) (i32.const 7)) (local.get $s))))))
