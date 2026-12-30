;; Trigger codegen's _consts table by using a memory offset >= 1<<24.
;; Pure-Go emit routes large-offset stores/loads through `_consts[N]`.
(module
  (memory (export "memory") 257)
  (func (export "read_at_16m") (result i32)
    (i32.load offset=16777216 (i32.const 0)))
  (func (export "write_at_16m") (param i32)
    (i32.store offset=16777216 (i32.const 0) (local.get 0))))
