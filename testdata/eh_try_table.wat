(module
  (type $v (func))
  (type $pair (func (param i32 i32) (result i32)))
  (tag $e (param i32))
  (tag $wide (param i32 i64 f32 f64))
  (tag $none)
  (table 3 funcref)
  (elem (i32.const 0) $throws $throwsNone $quiet)
  (memory (export "memory") 1)
  (global $kept (mut exnref) (ref.null exn))

  (func $throws (param i32) (if (local.get 0) (then (throw $e (local.get 0)))))
  (func $throwsNone (param i32) (if (local.get 0) (then (throw $none))))
  (func $quiet (param i32))
  (func $throwsWide (param i32)
    (throw $wide (local.get 0) (i64.const 0x100000002) (f32.const 0.5) (f64.const -2.25)))

  ;; which clause takes it: 1 for $e with its operand, 2 for $none, 3 for the rest
  (func $which (export "which") (param i32 i32) (result i32)
    (block $all
      (block $n
        (block $h (result i32)
          (try_table (catch $e $h) (catch $none $n) (catch_all $all)
            (if (i32.eq (local.get 0) (i32.const 3)) (then (call $throwsWide (i32.const 1))))
            (call_indirect (param i32) (local.get 1) (local.get 0))
            (return (i32.const 0)))
          (unreachable))
        (return (i32.add (i32.const 1000) )))
      (return (i32.const 2)))
    (i32.const 3))

  ;; the operands of every number type
  (func (export "operands") (param i32) (result f64)
    (local $i i32) (local $l i64) (local $f f32) (local $d f64)
    (block $h (result i32 i64 f32 f64)
      (try_table (catch $wide $h) (call $throwsWide (local.get 0)))
      (unreachable))
    (local.set $d) (local.set $f) (local.set $l) (local.set $i)
    (f64.add (f64.add (f64.convert_i32_s (local.get $i)) (f64.convert_i64_s (local.get $l)))
             (f64.add (f64.promote_f32 (local.get $f)) (local.get $d))))

  ;; a reference is raised again and an outer try_table takes it with its operand
  (func (export "again") (param i32) (result i32)
    (local $ref exnref)
    (block $outer (result i32)
      (try_table (catch $e $outer)
        (block $h (result i32 exnref)
          (try_table (catch_ref $e $h) (call $throws (local.get 0)))
          (return (i32.const -1)))
        (local.set $ref)
        (drop)
        ;; another exception in between does not change what $ref is
        (block $h2 (result i32)
          (try_table (catch $e $h2) (call $throws (i32.const 99)))
          (unreachable))
        (drop)
        (throw_ref (local.get $ref)))
      (unreachable)))

  ;; no clause takes it: it goes to the one outside, past a function
  (func $passes (param i32)
    (block $h (try_table (catch $none $h) (call $throws (local.get 0)))))
  (func (export "past") (param i32) (result i32)
    (block $h (result i32)
      (try_table (catch $e $h) (call $passes (local.get 0)))
      (i32.const 7)))

  ;; clauses of the same exception: the first one counts
  (func (export "first") (param i32) (result i32)
    (block $all
      (block $h (result i32)
        (try_table (catch_all $all) (catch $e $h) (call $throws (local.get 0)))
        (i32.const 5))
      (return))
    (i32.const 6))

  ;; the label of a loop, and locals that the body changed before
  (func (export "loop") (param $n i32) (result i32)
    (local $count i32)
    (loop $again (result i32)
      (try_table (result i32) (catch_all $again)
        (local.set $count (i32.add (local.get $count) (i32.const 1)))
        (call $throws (i32.lt_s (local.get $count) (local.get $n)))
        (local.get $count))))

  ;; the label of the function
  (func (export "returns") (param i32) (result i32)
    (try_table (catch $e 0) (call $throws (local.get 0)))
    (i32.const -7))

  ;; the label of the try_table around it
  (func (export "tryLabel") (param i32) (result i32)
    (try_table $t (result i32)
      (try_table (catch $e $t) (call $throws (local.get 0)))
      (i32.const 8)))

  ;; parameters and results of a try_table
  (func (export "params") (param i32) (result i32)
    (block $h (result i32)
      (i32.const 30) (i32.const 4)
      (try_table (param i32 i32) (result i32) (catch $e $h)
        (call $throws (local.get 0))
        (i32.sub))
      (i32.mul (i32.const 2))))

  ;; a loop with a parameter as the label
  (func (export "loopParam") (param i32) (result i32)
    (local $sum i32)
    (local.get 0)
    (loop $l (param i32) (result i32)
      (local.set 0)
      (local.set $sum (i32.add (local.get $sum) (local.get 0)))
      (if (i32.eqz (local.get 0)) (then (return (local.get $sum))))
      (try_table (catch $e $l)
        (call $throws (i32.sub (local.get 0) (i32.const 1))))
      (i32.add (local.get $sum) (i32.const 100))))

  ;; catch_all_ref, and a reference in a global, that another call raises
  (func (export "keep") (param i32) (result i32)
    (block $h (result exnref)
      (try_table (catch_all_ref $h) (call $throws (local.get 0)))
      (return (i32.const 0)))
    (global.set $kept)
    (i32.const 1))
  (func (export "raiseKept") (result i32)
    (block $h (result i32)
      (try_table (catch $e $h) (throw_ref (global.get $kept)))
      (unreachable)))

  ;; a reference as parameter, result and operand of a select
  (func $pick (param exnref exnref i32) (result exnref)
    (select (result exnref) (local.get 0) (local.get 1) (local.get 2)))
  (func $catches (param i32) (result exnref)
    (block $h (result exnref)
      (try_table (catch_all_ref $h) (call $throws (local.get 0)))
      (ref.null exn)))
  (func (export "picked") (param i32) (result i32)
    (block $h (result i32)
      (try_table (catch $e $h)
        (throw_ref (call $pick (call $catches (i32.const 11)) (call $catches (i32.const 12)) (local.get 0))))
      (unreachable)))
  (func (export "null") (param i32) (result i32)
    (if (ref.is_null (call $catches (local.get 0))) (then (return (i32.const 1))))
    (i32.const 0))
  (func (export "raiseNull") (throw_ref (ref.null exn)))
  (func (export "uncaught") (param i32) (throw_ref (call $catches (local.get 0))))

  ;; a tail call has left the try_table
  (func $tail (param i32) (result i32) (call $throws (local.get 0)) (i32.const 3))
  (func $tailCalls (param i32) (result i32)
    (block $h (result i32)
      (try_table (catch $e $h) (return_call $tail (local.get 0)))
      (unreachable)))
  (func (export "tail") (param i32) (result i32)
    (block $h (result i32)
      (try_table (result i32) (catch $e $h) (call $tailCalls (local.get 0)))
      (return))
    (i32.add (i32.const 40)))

  ;; a clause that nothing reaches, and a try_table that nothing reaches
  (func (export "quiet") (param i32) (result i32)
    (block $h (result i32)
      (try_table (catch $e $h) (local.set 0 (i32.add (local.get 0) (i32.const 1))))
      (return (local.get 0))
      (try_table (catch $e $h) (catch $e 1) (call $throws (i32.const 1)))
      (unreachable)))

  ;; stores before the exception stay
  (func (export "stores") (param i32) (result i32)
    (block $h
      (try_table (catch_all $h)
        (i32.store (i32.const 16) (local.get 0))
        (call $throws (i32.const 1))
        (i32.store (i32.const 16) (i32.const 0))))
    (i32.load (i32.const 16)))

  ;; an exception raised where a clause has branched to
  (func (export "second") (param i32) (result i32)
    (block $h (result i32)
      (try_table (catch $e $h)
        (block $g (result i32)
          (try_table (catch $e $g) (call $throws (local.get 0)))
          (i32.const 0))
        (throw $e (i32.add (i32.const 1))))
      (unreachable))))
