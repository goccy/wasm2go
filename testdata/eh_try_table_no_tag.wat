(module
  (func $throws (param i32)
    (if (local.get 0) (then (throw_ref (ref.null exn)))))
  (func (export "f") (param i32) (result i32)
    (block $h
      (try_table (catch_all $h) (call $throws (local.get 0)))
      (return (i32.const 5)))
    (i32.const 6)))
