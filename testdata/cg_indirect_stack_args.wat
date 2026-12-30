;; cg_indirect_stack_args.wat — calls through a table and of an import, with
;; more arguments than there are registers, next to direct calls.
(module
  (type $ints (func (param i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i32 i64) (result i32)))
  (type $floats (func (param f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f64 f32) (result f64)))
  (import "env" "take" (func $take (type $ints)))
  (table funcref (elem $ints $floats))
  (global $depth (mut i32) (i32.const 1000000))
  ;; pass — returns its argument. It calls itself once, since Go inlines one
  ;; level of a call: the one in it stays a call.
  (func $pass (param i32) (result i32)
    (global.set $depth (i32.sub (global.get $depth) (i32.const 1)))
    (if (i32.and (global.get $depth) (i32.const 1)) (then (return (call $pass (local.get 0)))))
    (local.get 0))
  ;; ints — the last arguments, one digit each.
  (func $ints (type $ints)
    (global.set $depth (i32.sub (global.get $depth) (i32.const 1)))
    (if (i32.eqz (global.get $depth)) (then (drop (call $pass (local.get 0)))))
    (i32.add (local.get 14) (i32.mul (i32.const 10)
      (i32.add (local.get 15) (i32.mul (i32.const 10)
        (i32.add (local.get 16) (i32.mul (i32.const 10)
          (i32.add (local.get 17) (i32.mul (i32.const 10)
            (i32.add (local.get 18) (i32.mul (i32.const 10) (i32.wrap_i64 (local.get 19)))))))))))))
  (func $floats (type $floats)
    (f64.add (local.get 14) (f64.mul (f64.const 10)
      (f64.add (local.get 15) (f64.mul (f64.const 10)
        (f64.add (local.get 16) (f64.mul (f64.const 10) (f64.promote_f32 (local.get 17)))))))))
  ;; run — a direct call between two that are not.
  (func (export "run") (param $a i32) (result f64)
    (local $x i32) (local $y i32) (local $z i32)
    (local.set $x (call_indirect (type $ints)
      (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0)
      (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0)
      (local.get $a) (call $pass (i32.add (local.get $a) (i32.const 1))) (i32.const 3) (i32.const 4) (local.get $a) (i64.const 6)
      (i32.const 0)))
    (local.set $y (call $ints
      (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0)
      (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0)
      (i32.const 6) (local.get $a) (i32.const 4) (local.get $x) (i32.const 2) (i64.const 1)))
    (local.set $z (call $take
      (local.get $x) (local.get $y) (i32.const 2) (i32.const 3) (i32.const 4) (i32.const 5) (i32.const 6)
      (i32.const 7) (i32.const 8) (i32.const 9) (i32.const 10) (i32.const 11) (i32.const 12) (i32.const 13)
      (i32.const 14) (i32.const 15) (local.get $a) (call $pass (i32.const 17)) (local.get $x) (i64.const 19)))
    (f64.add
      (f64.convert_i32_s (i32.add (local.get $x) (i32.add (local.get $y) (local.get $z))))
      (call_indirect (type $floats)
        (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0)
        (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0) (f64.const 0)
        (f64.const 0.5) (f64.convert_i32_s (call $pass (local.get $a))) (f64.const 0.25) (f32.const 0.125)
        (i32.const 1)))))
