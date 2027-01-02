(module
  (import "env" "e" (tag $e (param i32)))
  (import "env" "call" (func $call (param i32)))
  (tag $own (export "own") (param i64 i32))
  (memory 1)

  (func (export "throw") (param i32) (throw $e (local.get 0)))
  (func (export "throwOwn") (param i32) (throw $own (i64.const 7) (local.get 0)))

  ;; a reference to what the call throws, or null
  (func (export "refOf") (param i32) (result exnref)
    (block $h (result exnref)
      (try_table (catch_all_ref $h) (call $call (local.get 0)))
      (ref.null exn)))
  (func (export "raise") (param exnref) (throw_ref (local.get 0)))

  ;; the operand of the exception that the reference is to, and 1000 for $e or
  ;; 2000 for $own; 1 for one with another tag
  (func (export "value") (param exnref) (result i32)
    (local i32)
    (block $ofE (result i32)
      (block $ofOwn (result i64 i32)
        (block $other
          (try_table (catch $e $ofE) (catch $own $ofOwn) (catch_all $other)
            (throw_ref (local.get 0)))
          (unreachable))
        (return (i32.const 1)))
      (i32.add (i32.const 2000))
      (local.set 1)
      (drop)
      (return (local.get 1)))
    (i32.add (i32.const 1000))))
