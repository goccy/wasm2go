;; cg_shl_operand_arm64.wat — a 32-bit add, or and xor whose operand is a
;; left shift by a count that the Go compiler proves to be zero only
;; late: the count is selected by a condition on a value loaded twice,
;; under a branch that already decided it. Emitted as 32-bit Go
;; arithmetic, each of these functions makes the arm64 compiler panic
;; ("ARM(64) bit field width constant out of range", go1.25 to go1.27).
;;
;; $add, $or and $xor take the address of an i64 word, the address of a
;; count byte, and a value; the other operand is bit 14 of the word.
;; The plain exports check the arithmetic, including the wrap of a
;; shifted-out bit.
(module
  (memory (export "memory") 1)

  (func $count (param $p i32) (param $q i32) (result i32)
    (if (result i32) (i64.ne (i64.and (i64.load (local.get $p)) (i64.const 64)) (i64.const 0))
      (then (i32.load8_u (local.get $q)))
      (else (i32.const 0))))

  (func (export "add") (param $p i32) (param $q i32) (param $y i64) (result i32)
    (local $a i64) (local $s i32)
    (local.set $a (i64.load (local.get $p)))
    (if (i64.ne (i64.and (local.get $a) (i64.const 64)) (i64.const 0))
      (then (return (i32.const 0))))
    (if (i64.ne (i64.and (i64.load (local.get $p)) (i64.const 64)) (i64.const 0))
      (then (local.set $s (i32.load8_u (local.get $q)))))
    (i32.add
      (i32.and (i32.shr_u (i32.wrap_i64 (local.get $a)) (i32.const 14)) (i32.const 1))
      (i32.shl (i64.ne (local.get $y) (i64.const 0)) (local.get $s))))

  (func (export "or") (param $p i32) (param $q i32) (param $y i64) (result i32)
    (local $a i64) (local $s i32)
    (local.set $a (i64.load (local.get $p)))
    (if (i64.ne (i64.and (local.get $a) (i64.const 64)) (i64.const 0))
      (then (return (i32.const 0))))
    (if (i64.ne (i64.and (i64.load (local.get $p)) (i64.const 64)) (i64.const 0))
      (then (local.set $s (i32.load8_u (local.get $q)))))
    (i32.or
      (i32.and (i32.shr_u (i32.wrap_i64 (local.get $a)) (i32.const 14)) (i32.const 1))
      (i32.shl (i64.ne (local.get $y) (i64.const 0)) (local.get $s))))

  (func (export "xor") (param $p i32) (param $q i32) (param $y i64) (result i32)
    (local $a i64) (local $s i32)
    (local.set $a (i64.load (local.get $p)))
    (if (i64.ne (i64.and (local.get $a) (i64.const 64)) (i64.const 0))
      (then (return (i32.const 0))))
    (if (i64.ne (i64.and (i64.load (local.get $p)) (i64.const 64)) (i64.const 0))
      (then (local.set $s (i32.load8_u (local.get $q)))))
    (i32.xor
      (i32.and (i32.shr_u (i32.wrap_i64 (local.get $a)) (i32.const 14)) (i32.const 1))
      (i32.shl (i64.ne (local.get $y) (i64.const 0)) (local.get $s))))

  (func (export "add_shl") (param $x i32) (param $y i32) (param $s i32) (result i32)
    (i32.add (local.get $x) (i32.shl (local.get $y) (local.get $s))))
  (func (export "or_shl") (param $x i32) (param $y i32) (param $s i32) (result i32)
    (i32.or (local.get $x) (i32.shl (local.get $y) (local.get $s))))
  (func (export "xor_shl") (param $x i32) (param $y i32) (param $s i32) (result i32)
    (i32.xor (i32.shl (local.get $y) (local.get $s)) (local.get $x)))
)
