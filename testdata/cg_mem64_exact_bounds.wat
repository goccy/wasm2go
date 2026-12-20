;; Memory64 accesses on one address, for TestMem64ExactBounds: where memory
;; is no guarded reservation, each access compares its bytes with
;; memory.size unless an earlier comparison already covers them.
(module
  (memory (export "memory") i64 1)
  ;; The i64 load at p covers p+4 .. p+8 and p+7 .. p+8: one comparison.
  (func (export "narrower") (param i64) (result i64)
    (i64.add
      (i64.add
        (i64.load (local.get 0))
        (i64.load32_u offset=4 (local.get 0)))
      (i64.load8_u offset=7 (local.get 0))))
  ;; p+8 .. p+16 lies past the first load's bytes: two comparisons.
  (func (export "wider") (param i64) (result i64)
    (i64.add
      (i64.load (local.get 0))
      (i64.load offset=8 (local.get 0))))
  ;; The load at p covers the store at p+4 in the block it dominates: one
  ;; comparison.
  (func (export "dominated") (param i64 i32) (result i64)
    (local i64)
    (local.set 2 (i64.load (local.get 0)))
    (if (local.get 1)
      (then (i32.store offset=4 (local.get 0) (i32.const 7))))
    (local.get 2))
  ;; p .. p+8 and p+16 .. p+24 prove the bytes between them too, which the
  ;; third load reads: two comparisons.
  (func (export "between") (param i64) (result i64)
    (i64.add
      (i64.add
        (i64.load (local.get 0))
        (i64.load offset=16 (local.get 0)))
      (i64.load offset=8 (local.get 0))))
  ;; The load at 16 .. 24 shows memory.size to reach the store at 8 .. 16
  ;; too: one comparison.
  (func (export "constant") (param i64) (result i64)
    (local i64)
    (local.set 1 (i64.load (i64.const 16)))
    (i64.store (i64.const 8) (local.get 0))
    (local.get 1))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))
