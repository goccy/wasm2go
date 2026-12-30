;; An exception leaves an indirect call through a type that is equal to the
;; callee's and has another index. The operands are negative constants.
(module
  (tag $e (param i32 i64))
  (type $a (func (param i32) (result i32)))
  (type $b (func (param i32) (result i32)))
  (table 1 funcref)
  (elem (i32.const 0) $throws)
  (func $throws (type $a) (throw $e (i32.const -12) (i64.const -30)))
  (func (export "run") (result i32) (local i64)
    (try (result i32)
      (do (call_indirect (type $b) (i32.const 1) (i32.const 0)))
      (catch $e (local.set 0) (i32.add (i32.wrap_i64 (local.get 0)))))))
