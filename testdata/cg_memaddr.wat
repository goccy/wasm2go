;; Accesses whose address is a run-time value plus a large constant. The
;; emitted code reads the constant from a table (pass.HideMemAddends): where gc
;; knows the run-time value too, as in read_known, it would put the whole
;; address into the instruction, and Go's arm64 assembler refuses the pair of
;; f64 loads with it ("FLDPD 27325936(R0), (F0, F1): constant is not in pool").
(module
  (memory (export "memory") 420)
  (data (i32.const 27325936) "\00\00\00\00\00\00\f0\3f\00\00\00\00\00\00\00\40") ;; 1.0, 2.0
  (func (export "write_far") (param i32 i32)
    (i32.store offset=8
      (i32.add (local.get 0) (i32.const 100000))
      (local.get 1)))
  (func (export "read_far") (param i32) (result i32)
    (i32.load offset=8
      (i32.add (local.get 0) (i32.const 100000))))
  (func (export "read_neg") (param i32) (result i32)
    (i32.load offset=4
      (i32.add (local.get 0) (i32.const -65536))))
  (func (export "read_known") (param i32) (result i32) (local i32)
    (if (result i32) (i32.eq (local.get 0) (i32.const 40))
      (then
        (local.set 1 (i32.add (local.get 0) (i32.const 27325896)))
        (i32.trunc_f64_s (f64.add (f64.load (local.get 1)) (f64.load offset=8 (local.get 1)))))
      (else (i32.const 0))))
  ;; read_known_sum — a constant and offsets that are large only together.
  (func (export "read_known_sum") (param i32) (result i32) (local i32)
    (if (result i32) (i32.eq (local.get 0) (i32.const 27321836))
      (then
        (local.set 1 (i32.add (local.get 0) (i32.const 100)))
        (i32.trunc_f64_s (f64.add (f64.load offset=4000 (local.get 1)) (f64.load offset=4008 (local.get 1)))))
      (else (i32.const 0)))))
