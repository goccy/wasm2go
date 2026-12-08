;; cg_step_budget.wat — code whose steps the host counts and limits
;; (Options.StepBudget): loops, an endless loop, recursion with no loop,
;; and a loop that calls the host.
(module
  (import "host" "tick" (func $tick (param i32)))
  (memory 1)

  ;; n passes of one loop
  (func (export "count") (param $n i32) (result i32)
    (local $i i32)
    (block $out
      (loop $again
        (br_if $out (i32.ge_u (local.get $i) (local.get $n)))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $again)))
    (local.get $i))

  ;; a loop that never ends
  (func (export "spin")
    (loop $again (br $again)))

  ;; recursion n deep, with no loop
  (func $down (export "down") (param $n i32) (result i32)
    (if (result i32) (i32.eqz (local.get $n))
      (then (i32.const 0))
      (else (i32.add (i32.const 1) (call $down (i32.sub (local.get $n) (i32.const 1)))))))

  ;; n passes of a loop that calls the host with its counter
  (func (export "ticks") (param $n i32)
    (local $i i32)
    (block $out
      (loop $again
        (br_if $out (i32.ge_u (local.get $i) (local.get $n)))
        (call $tick (local.get $i))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $again))))

  ;; nested loops: n times m passes of the inner one
  (func (export "nested") (param $n i32) (param $m i32) (result i32)
    (local $i i32) (local $j i32) (local $sum i32)
    (block $outer_done
      (loop $outer
        (br_if $outer_done (i32.ge_u (local.get $i) (local.get $n)))
        (local.set $j (i32.const 0))
        (block $inner_done
          (loop $inner
            (br_if $inner_done (i32.ge_u (local.get $j) (local.get $m)))
            (local.set $sum (i32.add (local.get $sum) (i32.const 1)))
            (local.set $j (i32.add (local.get $j) (i32.const 1)))
            (br $inner)))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $outer)))
    (local.get $sum)))
