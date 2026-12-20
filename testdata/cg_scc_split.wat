;; Two groups of mutually recursive functions for TestPlanLinknamePackagesSplitsLargeSCCs:
;; $a0 and $a1 call each other and carry padding (a long run of nops), so
;; their group outgrows a small package budget; $b0 and $b1 call each other
;; and are small.
(module
  (func $a0 (export "a0") (param i32) (result i32)
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    (if (result i32) (local.get 0)
      (then (call $a1 (i32.sub (local.get 0) (i32.const 1))))
      (else (i32.const 0))))
  (func $a1 (param i32) (result i32)
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop nop
    (call $a0 (local.get 0)))
  (func $b0 (export "b0") (param i32) (result i32)
    (if (result i32) (local.get 0)
      (then (call $b1 (i32.sub (local.get 0) (i32.const 1))))
      (else (i32.const 1))))
  (func $b1 (param i32) (result i32)
    (call $b0 (local.get 0))))
