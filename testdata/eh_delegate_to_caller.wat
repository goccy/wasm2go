;; delegate 1 in a try of the function's own body names the function.
(module
  (tag $e)
  (func $skips (result i32)
    (try (result i32)
      (do (try (result i32) (do (throw $e)) (delegate 1)))
      (catch_all (i32.const 5))))
  (func (export "run") (result i32)
    (try (result i32) (do (call $skips)) (catch_all (i32.const 7)))))
