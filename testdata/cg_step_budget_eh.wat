;; cg_step_budget_eh.wat — steps taken by code that throws, caught by
;; its caller (Options.StepBudget): the callee's steps count although
;; the call does not return.
(module
  (tag $e (param i32))

  ;; n passes of a loop, then a throw
  (func $burn (param $n i32)
    (local $i i32)
    (block $out
      (loop $again
        (br_if $out (i32.ge_u (local.get $i) (local.get $n)))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $again)))
    (throw $e (local.get $i)))

  ;; m calls of burn(n), each caught
  (func (export "caught") (param $m i32) (param $n i32) (result i32)
    (local $k i32) (local $sum i32)
    (block $out
      (loop $again
        (br_if $out (i32.ge_u (local.get $k) (local.get $m)))
        (try
          (do (call $burn (local.get $n)))
          (catch $e (local.set $sum (i32.add (local.get $sum)))))
        (local.set $k (i32.add (local.get $k) (i32.const 1)))
        (br $again)))
    (local.get $sum))

  ;; as caught, with a branch out of the try's body: the try is left by
  ;; a path that is neither its end nor a throw
  (func (export "caughtBreak") (param $m i32) (param $n i32) (result i32)
    (local $k i32) (local $sum i32)
    (block $out
      (loop $again
        (try
          (do
            (br_if $out (i32.ge_u (local.get $k) (local.get $m)))
            (call $burn (local.get $n)))
          (catch $e (local.set $sum (i32.add (local.get $sum)))))
        (local.set $k (i32.add (local.get $k) (i32.const 1)))
        (br $again)))
    (local.get $sum)))
