;; mem64_large_const_address.wat — a memory64 module whose loads have
;; constant addresses large enough for the generated code's table of
;; large constants, one of them above 4 GiB (past the memory, so it
;; traps): such a value does not fit a 32-bit host's uintptr.
(module
  (memory i64 1)
  (func (export "near") (result i32)
    (i32.store (i64.const 8192) (i32.const 7))
    (i32.load (i64.const 8192)))
  (func (export "far") (result i32)
    (i32.load (i64.const 0x100000008))))
