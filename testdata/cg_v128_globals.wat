;; cg_v128_globals.wat — globals of the type v128 between others: their initial
;; values, and their use in a loop, across a call and in a swap.
(module
  (memory (export "memory") 1)

  (global $before i32 (i32.const 7))
  (global $step v128 (v128.const i64x2 0x0102030405060708 -2))
  (global $sum (mut v128) (v128.const i64x2 0xfedcba9876543210 5))
  (global $unset (mut v128) (v128.const i64x2 0 0))
  (global $after (mut i64) (i64.const 11))

  ;; adds $step to $sum n times
  (func $advance (export "advance") (param $n i32)
    (block $done
      (loop $next
        (br_if $done (i32.eqz (local.get $n)))
        (global.set $sum (i64x2.add (global.get $sum) (global.get $step)))
        (local.set $n (i32.sub (local.get $n) (i32.const 1)))
        (br $next))))

  ;; $sum of before a call that changes it, xor $sum after it
  (func (export "across") (result i64)
    (local $v v128)
    (local.set $v (global.get $sum))
    (call $advance (i32.const 3))
    (local.set $v (v128.xor (local.get $v) (global.get $sum)))
    (i64.xor (i64x2.extract_lane 0 (local.get $v)) (i64x2.extract_lane 1 (local.get $v))))

  ;; swaps $sum and $unset
  (func (export "swap")
    (local $v v128)
    (local.set $v (global.get $sum))
    (global.set $sum (global.get $unset))
    (global.set $unset (local.get $v)))

  (func (export "store") (param $at i32)
    (v128.store (local.get $at) (global.get $step))
    (v128.store offset=16 (local.get $at) (global.get $sum))
    (v128.store offset=32 (local.get $at) (global.get $unset))
    (i64.store offset=48 (local.get $at) (global.get $after))
    (i32.store offset=56 (local.get $at) (global.get $before)))

  (func (export "load") (param $at i32) (result i64)
    (i64.load (local.get $at))))
