;; Integer constants in the positions where the emitter writes them
;; without their conversion (operators, assignments, results, call
;; arguments, shift counts, unsigned comparisons), with the values at
;; the edges of their types: -1, the minimum of each width, counts past
;; the width.
(module
  (memory 1)
  (global $g32 (mut i32) (i32.const 0))
  (global $g64 (mut i64) (i64.const 0))

  (type $pickT (func (param i32 i64 i32) (result i64)))
  (table 1 funcref)
  (elem (i32.const 0) $pick)

  ;; With a loop, so that its calls are not inlined and keep their
  ;; constant arguments.
  (func $pick (type $pickT)
    (local $n i32)
    (local.set $n (i32.const 3))
    (loop $l
      (local.set 1 (i64.add (local.get 1) (i64.const 1)))
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br_if $l (local.get $n)))
    (i64.add (i64.extend_i32_s (local.get 0))
             (i64.add (local.get 1) (i64.extend_i32_u (local.get 2)))))
  (func (export "call_indirect_consts") (param i32 i64) (result i64)
    (call_indirect (type $pickT) (i32.const -2147483648) (local.get 1) (i32.const -1) (local.get 0)))

  ;; unsigned comparisons with a constant on either side
  (func (export "ltu_m1") (param i32) (result i32)
    (i32.lt_u (local.get 0) (i32.const -1)))
  (func (export "leu_m2_left") (param i32) (result i32)
    (i32.le_u (i32.const -2) (local.get 0)))
  (func (export "ltu64_min") (param i64) (result i32)
    (i64.lt_u (local.get 0) (i64.const 0x8000000000000000)))
  (func (export "leu64_m1_left") (param i64) (result i32)
    (i64.le_u (i64.const -1) (local.get 0)))

  ;; signed operators and comparisons with edge constants
  (func (export "add_min32") (param i32) (result i32)
    (i32.add (local.get 0) (i32.const -2147483648)))
  (func (export "sub_neg") (param i32) (result i32)
    (i32.sub (local.get 0) (i32.const -5)))
  (func (export "mul_neg64") (param i64) (result i64)
    (i64.mul (i64.const -3) (local.get 0)))
  (func (export "and_neg") (param i32) (result i32)
    (i32.and (local.get 0) (i32.const -1073741825)))
  (func (export "eq_min64") (param i64) (result i32)
    (i64.eq (local.get 0) (i64.const 0x8000000000000000)))
  (func (export "add_min64") (param i64) (result i64)
    (i64.add (local.get 0) (i64.const 0x8000000000000000)))
  (func (export "lts_m1") (param i32) (result i32)
    (if (result i32) (i32.lt_s (i32.const -1) (local.get 0))
      (then (i32.const 7)) (else (i32.const -7))))

  ;; shift counts: past the width, negative, constant left operands
  (func (export "shl_33") (param i32) (result i32)
    (i32.shl (local.get 0) (i32.const 33)))
  (func (export "shl_m1") (param i32) (result i32)
    (i32.shl (local.get 0) (i32.const -1)))
  (func (export "shrs_31") (param i32) (result i32)
    (i32.shr_s (local.get 0) (i32.const 31)))
  (func (export "shru64_65") (param i64) (result i64)
    (i64.shr_u (local.get 0) (i64.const 65)))
  (func (export "shru64_const_left") (param i64) (result i64)
    (i64.shr_u (i64.const -1) (local.get 0)))
  (func (export "shru_const_left") (param i32) (result i32)
    (i32.shr_u (i32.const -16) (local.get 0)))
  (func (export "shl_const_left") (param i32) (result i32)
    (i32.shl (i32.const 1) (local.get 0)))

  ;; results, call arguments, globals, memory cells
  (func (export "ret_min64") (result i64)
    (i64.const 0x8000000000000000))
  (func (export "ret_m1") (param i32) (result i32)
    (if (result i32) (local.get 0)
      (then (i32.const -1)) (else (i32.const 2147483647))))
  (func (export "call_consts") (param i64) (result i64)
    (call $pick (i32.const -2147483648) (local.get 0) (i32.const -1)))
  (func (export "globals") (param i32) (result i64)
    (global.set $g32 (i32.const -2147483648))
    (global.set $g64 (i64.const 0x8000000000000000))
    (i64.add (i64.extend_i32_s (i32.add (global.get $g32) (local.get 0)))
             (global.get $g64)))
  (func (export "stores") (param i32) (result i64)
    (i32.store (local.get 0) (i32.const -1))
    (i64.store offset=8 (local.get 0) (i64.const -9223372036854775807))
    (i64.add (i64.extend_i32_u (i32.load (local.get 0)))
             (i64.load offset=8 (local.get 0))))

  ;; a loop whose phis start from constants
  (func (export "loop_sum") (param i32) (result i64)
    (local i32 i64)
    (local.set 1 (i32.const -3))
    (local.set 2 (i64.const 0x7fffffffffffffff))
    (block
      (loop
        (br_if 1 (i32.ge_s (local.get 1) (local.get 0)))
        (local.set 2 (i64.add (local.get 2) (i64.const -1)))
        (local.set 1 (i32.add (local.get 1) (i32.const 1)))
        (br 0)))
    (local.get 2))
)
