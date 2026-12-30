;; try blocks without a catch clause.
(module
  (tag $e)
  (func $throw_if (param i32) (result i32)
    (if (local.get 0) (then (throw $e)))
    (i32.const 1))
  ;; 1 without an exception, 10 with one.
  (func $caught (param i32) (result i32)
    (try (result i32)
      (do (try (result i32) (do (call $throw_if (local.get 0)))))
      (catch $e (i32.const 10))))
  (func $passed (param i32) (result i32)
    (try (result i32) (do (call $throw_if (local.get 0)))))
  (func (export "run") (result i32)
    (i32.add
      (i32.add (call $caught (i32.const 0)) (call $caught (i32.const 1)))
      (try (result i32) (do (call $passed (i32.const 1))) (catch_all (i32.const 1))))))
