;; cg_vector_loop_values.wat — vector loops with values that are read after the loop,
;; that a loop which does not run leaves alone, or that change in the loop. The
;; loops of cg_loop_values.wat, whose bodies can be copied, run at least once,
;; store nothing and lie in no other loop; most of these do.
(module
  (type $loop (func (param i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1 1)
  (global $left (mut i32) (i32.const 0)) ;; iterations of an outer loop
  (table funcref (elem
    ;; The first ones may run no iteration.
    $const_left $last_vector $same_vectors $scalar_address $start_vector $past_pointer
    $rest_of_two $signed_counter
    $old_pointer $old_counter $old_vector $old_address $old_difference $next_address $walked
    $inner_vector $inner_pointer $new_factor $floor_counter $then_const $then_stride $flag
    $swap $shift $stored_scalar $const_store $same_store $reload
    $below $below_store $sum_of_sum $late_store $lane))
  (func (export "fill") (local $a i32)
    (loop $l
      (i32.store (local.get $a) (i32.add (i32.mul (local.get $a) (i32.const 0x01010101)) (i32.const 1)))
      (br_if $l (i32.lt_u (local.tee $a (i32.add (local.get $a) (i32.const 4))) (i32.const 65536)))))
  ;; sum — a number that depends on the whole memory.
  (func (export "sum") (result i64) (local $a i32) (local $x i64)
    (loop $l
      (local.set $x (i64.add (i64.mul (local.get $x) (i64.const 6364136223846793005)) (i64.load (local.get $a))))
      (br_if $l (i32.lt_u (local.tee $a (i32.add (local.get $a) (i32.const 8))) (i32.const 65536))))
    (local.get $x))
  (func (export "run") (param $f i32) (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (call_indirect (type $loop) (local.get $p) (local.get $q) (local.get $s) (local.get $i) (local.get $n) (local.get $f)))

  ;; A constant that the loop leaves in a variable.
  (func $const_left (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $i (i32.const 7))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $i))))
  ;; The vector of the last iteration, if there was one.
  (func $last_vector (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $cur v128)
    (local.set $cur (i32x4.splat (local.get $i)))
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $cur (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64x2.extract_lane 1 (local.get $cur))))
  ;; Two vectors that are the same from the second iteration on.
  (func $same_vectors (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $a v128) (local $b v128) (local $t v128)
    (local.set $a (i32x4.splat (local.get $i)))
    (local.set $b (i32x4.splat (local.get $s)))
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $t (i32x4.add (i32x4.mul (local.get $a) (local.get $b)) (v128.load (local.get $p))))
      (v128.store (local.get $q) (local.get $t))
      (local.set $a (local.get $t))
      (local.set $b (local.get $t))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $a)) (i64x2.extract_lane 1 (local.get $b))))
  ;; A scalar at an address that the loop does not change.
  (func $scalar_address (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (i32x4.splat (i32.load (local.get $s))))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; An accumulator that does not start at 0.
  (func $start_vector (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (local.set $acc (i32x4.splat (local.get $i)))
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; An address computed from the pointer after the loop.
  (func $past_pointer (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (block $x (loop $l
      (br_if $x (i32.eqz (local.get $n)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (i32.add (local.get $p) (i32.const 7)))))
  ;; A loop that is left with up to two of its steps to do.
  (func $rest_of_two (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (block $x (loop $l
      (br_if $x (i32.lt_u (local.get $n) (i32.const 4)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 2)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $n))))
  ;; A counter that may be below 0 before the loop.
  (func $signed_counter (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (local.set $n (i32.sub (local.get $n) (i32.const 2)))
    (block $x (loop $l
      (br_if $x (i32.lt_s (local.get $n) (i32.const 1)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br $l)))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $n))))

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
  ;; A factor that is what the loop had accumulated, from its end on.
  (func $new_factor (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $k v128) (local $m i32) (local $a i32)
    (local.set $k (i32x4.splat (local.get $s)))
    (global.set $left (local.get $i))
    (block $x (block $y (loop $o
      (br_if $x (i32.eqz (global.get $left)))
      (br_if $y (i32.eq (global.get $left) (i32.const 77)))
      (global.set $left (i32.sub (global.get $left) (i32.const 1)))
      (local.set $a (local.get $p))
      (local.set $m (local.get $n))
      (local.set $acc (i32x4.splat (i32.const 0)))
      (loop $l
        (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $a)) (local.get $k))))
        (local.set $a (i32.add (local.get $a) (i32.const 32)))
        (br_if $l (local.tee $m (i32.sub (local.get $m) (i32.const 1)))))
      (local.set $k (local.get $acc))
      (br $o)))
      (return (i64.const 77)))
    (i64x2.extract_lane 0 (local.get $k)))
  ;; Its address, a sum of two variables.
  (func $old_address (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $a i32)
    (loop $l
      (local.set $a (i32.add (local.get $p) (local.get $q)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $a)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $a))))
  ;; An address that is a difference of two variables.
  (func $old_difference (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $a i32)
    (loop $l
      (local.set $a (i32.sub (local.get $p) (local.get $s)))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $a)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $a))))
  ;; An address that the loop computes from the pointer of the next iteration.
  (func $next_address (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $q))))
  ;; How far the pointer went, and 7.
  (func $walked (export "walked") (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (local.set $s (local.get $p))
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (i32.sub (i32.add (local.get $p) (i32.const 7)) (local.get $s)))))
  ;; A loop in a loop, which reads what the inner one had accumulated before
  ;; its last iteration.
  (func $inner_vector (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $old v128) (local $m i32) (local $r i64)
    (loop $o
      (local.set $m (local.get $n))
      (loop $l
        (local.set $old (local.get $acc))
        (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
        (local.set $p (i32.add (local.get $p) (i32.const 32)))
        (br_if $l (local.tee $m (i32.sub (local.get $m) (i32.const 1)))))
      (local.set $r (i64.add (i64.mul (local.get $r) (i64.const 3)) (i64x2.extract_lane 0 (local.get $old))))
      (br_if $o (local.tee $i (i32.sub (local.get $i) (i32.const 1)))))
    (local.get $r))
  ;; The same with the pointer, which starts over for each inner loop.
  (func $inner_pointer (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $a i32) (local $m i32) (local $r i64)
    (loop $o
      (local.set $a (local.get $p))
      (local.set $m (local.get $n))
      (loop $l
        (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $a)) (v128.load offset=16 (local.get $a)))))
        (local.set $a (i32.add (local.get $a) (i32.const 32)))
        (br_if $l (local.tee $m (i32.sub (local.get $m) (i32.const 1)))))
      (local.set $r (i64.add (i64.mul (local.get $r) (i64.const 3)) (i64.extend_i32_u (local.get $a))))
      (br_if $o (local.tee $i (i32.sub (local.get $i) (i32.const 1)))))
    (i64.add (local.get $r) (i64x2.extract_lane 0 (local.get $acc))))
  ;; The counter of the last iteration of a loop that ends at a floor.
  (func $floor_counter (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128) (local $old i32)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $old (local.get $n))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 4))) (i32.const 3))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (local.get $old))))

  ;; An address that is a constant from the second iteration on.
  (func $then_const (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $q)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (local.set $q (i32.const 64))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A step that is.
  (func $then_stride (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $q)))))
      (local.set $p (i32.add (local.get $p) (local.get $s)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (local.set $s (i32.const 32))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A factor that is.
  (func $flag (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (i32x4.splat (local.get $i)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (local.set $i (i32.const 7))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; Two addresses that take turns.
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
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64.extend_i32_u (i32.add (i32.mul (local.get $q) (i32.const 7)) (local.get $s)))))

  ;; A scalar at an address that the loop may store to.
  (func $stored_scalar (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (i32x4.splat (i32.load (local.get $s))))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A store of a constant in each iteration.
  (func $const_store (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (i32.store (local.get $q) (i32.const 0))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; The same to where the loop loads from.
  (func $same_store (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (i32.store (local.get $p) (i32.const 0))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A scalar before and after a store that may go to where it is.
  (func $reload (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $r i64)
    (loop $l
      (local.set $r (i64.add (i64.mul (local.get $r) (i64.const 3)) (i64.extend_i32_u (i32.load (local.get $p)))))
      (v128.store (local.get $q) (i32x4.splat (local.get $n)))
      (local.set $r (i64.add (i64.mul (local.get $r) (i64.const 3)) (i64.extend_i32_u (i32.load (local.get $p)))))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (local.get $r))

  ;; A pointer that may start below 0, of which every address is above it.
  (func $below (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i32.add (local.get $p) (i32.const 16))) (v128.load32_splat (i32.add (local.get $p) (i32.const 32))))))
      (local.set $p (i32.add (local.get $p) (i32.const 48)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; The same with a store.
  (func $below_store (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i32.add (local.get $p) (i32.const 16))) (v128.load32_splat (i32.add (local.get $p) (i32.const 32))))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 48)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; An address that is the sum of a variable and of a variable and a constant.
  (func $sum_of_sum (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul
        (v128.load offset=96 (i32.add (local.get $q) (i32.add (local.get $s) (i32.const 16))))
        (v128.load (i32.add (local.get $p) (local.get $q))))))
      (local.set $q (i32.add (local.get $q) (i32.const 80)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 1))) (i32.const 0))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A store of the vector that the iteration before computed.
  (func $late_store (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (v128.store (local.get $s) (local.get $acc))
      (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 0 (local.get $acc)))
  ;; A lane loaded into the vector that the iteration before computed.
  (func $lane (param $p i32) (param $q i32) (param $s i32) (param $i i32) (param $n i32) (result i64)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (v128.load32_lane 1 (local.get $q) (local.get $acc)) (v128.load (local.get $p))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (local.set $q (i32.add (local.get $q) (i32.const 4)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64.add (i64x2.extract_lane 0 (local.get $acc)) (i64x2.extract_lane 1 (local.get $acc)))))
