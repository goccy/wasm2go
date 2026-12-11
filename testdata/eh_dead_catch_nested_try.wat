;; A try whose body cannot raise, with a catch $a whose handler holds a try
;; with catch_all + rethrow 0 (the C++ shape of a typed catch that runs
;; cleanup code). No exception reaches the catch $a, so its whole clause is
;; dead and must be dropped, and run() returns the body's 7.
(module
  (tag $a (param i32))
  (func $quiet (result i32)
    i32.const 7)
  (func (export "run") (result i32)
    try (result i32)
      call $quiet
    catch $a
      drop
      try
        call $quiet
        drop
      catch_all
        rethrow 0
      end
      i32.const 0
    end))
