;; cg_v128_calls.wat — v128 parameters and results: in direct calls, in calls
;; through a table and of imports, and of an exported function.
(module
  (type $swap (func (param v128 i32) (result v128)))
  (import "env" "take" (func $take (param i32 v128 i64)))
  (import "env" "give" (func $give (type $swap)))
  (memory 1)
  (table funcref (elem $swap $give))
  (global $depth (mut i32) (i32.const 1000000))
  (global $sum (mut i64) (i64.const 0))
  ;; swap — the halves of v, exchanged, plus n. Like the functions below, it
  ;; calls itself once, since Go inlines one level of a call: the one in it
  ;; stays a call.
  (func $swap (export "swap") (type $swap)
    (global.set $depth (i32.sub (global.get $depth) (i32.const 1)))
    (if (i32.and (global.get $depth) (i32.const 1)) (then (return (call $swap (local.get 0) (local.get 1)))))
    (i32x4.add
      (i8x16.shuffle 8 9 10 11 12 13 14 15 0 1 2 3 4 5 6 7 (local.get 0) (local.get 0))
      (i32x4.splat (local.get 1))))
  (func $load (param i32) (result v128)
    (global.set $depth (i32.sub (global.get $depth) (i32.const 1)))
    (if (i32.and (global.get $depth) (i32.const 1)) (then (return (call $load (local.get 0)))))
    (v128.load (local.get 0)))
  (func $add (param i64)
    (global.set $depth (i32.sub (global.get $depth) (i32.const 1)))
    (if (i32.and (global.get $depth) (i32.const 1)) (then (call $add (local.get 0)) (return)))
    (global.set $sum (i64.add (i64.mul (global.get $sum) (i64.const 31)) (local.get 0))))
  (func $mix (param v128)
    (call $add (i64x2.extract_lane 0 (local.get 0)))
    (call $add (i64x2.extract_lane 1 (local.get 0))))
  ;; vectors — a vector that is loaded, one that is computed, and zeros.
  (func (export "vectors") (param $p i32) (result i64)
    (v128.store (i32.const 16) (v128.const i32x4 1 2 3 4))
    (global.set $sum (i64.const 0))
    (call $mix (call $swap (call $load (local.get $p)) (i32.const 5)))
    (call $mix (call $swap (i32x4.splat (local.get $p)) (i32.const 6)))
    (call $mix (call $swap (v128.const i32x4 0 0 0 0) (i32.const 7)))
    (call $take (i32.const 1) (v128.load (local.get $p)) (i64.const 2))
    (call $take (i32.const 3) (v128.const i32x4 0 0 0 0) (i64.const 4))
    (call $mix (call $give (v128.load (local.get $p)) (i32.const 8)))
    (global.get $sum))
  ;; table — the result of a call through a table, read after a branch that has
  ;; a direct call on one side.
  (func (export "table") (param $p i32) (param $i i32) (param $call i32) (result i64) (local $v v128)
    (v128.store (i32.const 16) (v128.const i32x4 1 2 3 4))
    (global.set $sum (i64.const 0))
    (local.set $v (call_indirect (type $swap) (v128.load (local.get $p)) (i32.const 9) (local.get $i)))
    (if (local.get $call)
      (then (call $add (i64.const 10)))
      (else (call $add (i64x2.extract_lane 1 (local.get $v)))))
    (i64.add (global.get $sum) (i64x2.extract_lane 0 (local.get $v))))
  ;; lane — a call through a table whose index is a lane of a vector that a
  ;; loop changes.
  (func (export "lane") (param $n i32) (result i64) (local $v v128)
    (local.set $v (i32x4.splat (local.get $n)))
    (loop $top
      (local.set $v (i32x4.add (local.get $v) (v128.const i32x4 0 1 2 3)))
      (br_if $top (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i64x2.extract_lane 1
      (call_indirect (type $swap) (v128.const i32x4 1 2 3 4) (i32.const 1)
        (i32.and (i32x4.extract_lane 2 (local.get $v)) (i32.const 1))))))
