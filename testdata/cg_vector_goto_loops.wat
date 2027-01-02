;; Vector loops in functions that are written with labels and gotos, because an
;; outer loop has two exits.
(module
  (memory (export "memory") 1)
  (global $left (mut i32) (i32.const 0))
  (global $seen (mut i32) (i32.const 0))
  (type $f (func (param i32 i32 i32) (result i64)))
  (table funcref (elem $in_list $in_arm))
  (func (export "fill") (local $i i32)
    (global.set $seen (i32.const 0))
    (loop $l
      (i32.store (local.get $i) (i32.mul (i32.add (local.get $i) (i32.const 12345)) (i32.const 0x9E3779B1)))
      (br_if $l (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 4))) (i32.const 65536)))))
  (func (export "seen") (result i32) (global.get $seen))
  ;; p: address, rounds: of the outer loop, n: of the inner one, above 0
  (func (export "run") (param $f i32) (param $p i32) (param $rounds i32) (param $n i32) (result i64)
    (call_indirect (type $f) (local.get $p) (local.get $rounds) (local.get $n) (local.get $f)))

  ;; The vector loop is in the list of the outer one, and a store follows it.
  (func $in_list (type $f) (param $p i32) (param $rounds i32) (param $n i32) (result i64)
    (local $acc v128) (local $m i32) (local $a i32)
    (global.set $left (local.get $rounds))
    (block $x (block $y (loop $o
      (br_if $x (i32.eqz (global.get $left)))
      (br_if $y (i32.eq (global.get $left) (i32.const 77)))
      (global.set $left (i32.sub (global.get $left) (i32.const 1)))
      (local.set $a (local.get $p))
      (local.set $m (local.get $n))
      (loop $l
        (local.set $acc (i32x4.add (local.get $acc) (i32x4.mul (v128.load (local.get $a)) (v128.load offset=16 (local.get $a)))))
        (local.set $a (i32.add (local.get $a) (i32.const 32)))
        (br_if $l (local.tee $m (i32.sub (local.get $m) (i32.const 1)))))
      (global.set $seen (i32.add (global.get $seen) (i32.const 1)))
      (br $o)))
     (return (i64.const 77)))
    (i64x2.extract_lane 0 (local.get $acc)))

  ;; The vector loop is in the arm of an `if`, and a merge follows it.
  (func $in_arm (type $f) (param $p i32) (param $rounds i32) (param $n i32) (result i64)
    (local $acc v128) (local $m i32) (local $a i32)
    (global.set $left (local.get $rounds))
    (block $x (block $y (loop $o
      (br_if $x (i32.eqz (global.get $left)))
      (br_if $y (i32.eq (global.get $left) (i32.const 77)))
      (global.set $left (i32.sub (global.get $left) (i32.const 1)))
      (if (i32.and (global.get $left) (i32.const 1)) (then
        (local.set $a (local.get $p))
        (local.set $m (local.get $n))
        (loop $l
          (local.set $acc (i32x4.add (local.get $acc) (v128.load (local.get $a))))
          (local.set $a (i32.add (local.get $a) (i32.const 16)))
          (br_if $l (local.tee $m (i32.sub (local.get $m) (i32.const 1)))))))
      (br $o)))
     (return (i64.const 77)))
    (i64x2.extract_lane 0 (local.get $acc)))
)
