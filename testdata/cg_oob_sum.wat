;; cg_oob_sum.wat — accesses at a run-time address plus a static offset. The
;; address wraps at 2^32, but the sum of the two does not: from 2^32 on it is
;; outside the memory.
(module
  (memory (export "memory") 2)
  (data (i32.const 8) "\01\00\00\00\02\00\00\00")

  ;; w_1_0 — a load with a small offset.
  (func (export "w_1_0") (param i32 i32) (result i64)
    (i64.load32_u offset=8 (local.get 0)))

  ;; w_1_1 — a load with a large one.
  (func (export "w_1_1") (param i32 i32) (result i64)
    (i64.load8_u offset=70000 (local.get 0)))

  ;; w_1_2 — a store.
  (func (export "w_1_2") (param i32 i32) (result i64)
    (i64.store offset=16 (local.get 0) (i64.const 7))
    (i64.load offset=16 (local.get 0)))

  ;; w_1_3 — an atomic load.
  (func (export "w_1_3") (param i32 i32) (result i64)
    (i64.atomic.load32_u offset=8 (local.get 0)))

  ;; w_1_4 — an atomic read-modify-write.
  (func (export "w_1_4") (param i32 i32) (result i64)
    (i64.atomic.rmw.add offset=24 (local.get 0) (i64.const 1)))

  ;; w_1_5 — an address that is a sum itself, with a large constant.
  (func (export "w_1_5") (param i32 i32) (result i64)
    (i64.load32_u offset=4 (i32.add (local.get 0) (i32.const 70000))))

  ;; w_1_6 — a vector load.
  (func (export "w_1_6") (param i32 i32) (result i64)
    (i64x2.extract_lane 0 (v128.load offset=16 (local.get 0))))

  ;; w_1_7 — a vector store.
  (func (export "w_1_7") (param i32 i32) (result i64)
    (v128.store offset=32 (local.get 0) (v128.const i64x2 3 4))
    (i64.load offset=32 (local.get 0)))

  ;; w_1_8 — a load of one lane.
  (func (export "w_1_8") (param i32 i32) (result i64)
    (i64.extend_i32_u (i32x4.extract_lane 1
      (v128.load32_lane offset=8 1 (local.get 0) (v128.const i64x2 0 0)))))

  ;; The rest scale the vector (1, 2, 0, 0) by an f32 from memory, which is
  ;; loaded inside the fused region of the vector operations, but for the last.
  (data (i32.const 80) "\01\00\00\00\02\00\00\00")
  (data (i32.const 96) "\00\00\40\40\03\00")
  (data (i32.const 70012) "\00\00\80\40")

  ;; w_1_9 — a small offset.
  (func (export "w_1_9") (param i32 i32) (result i64) (local v128)
    (local.set 2 (f32x4.mul
      (f32x4.convert_i32x4_s (v128.load offset=80 (local.get 1)))
      (f32x4.splat (f32.load offset=96 (local.get 0)))))
    (i64.trunc_sat_f32_s (f32x4.extract_lane 1 (f32x4.add (local.get 2) (local.get 2)))))

  ;; w_1_10 — a large one, and an address that is a sum itself.
  (func (export "w_1_10") (param i32 i32) (result i64) (local v128)
    (local.set 2 (f32x4.mul
      (f32x4.convert_i32x4_s (v128.load offset=80 (local.get 1)))
      (f32x4.splat (f32.load offset=70000 (i32.add (local.get 0) (i32.const 112))))))
    (i64.trunc_sat_f32_s (f32x4.extract_lane 1 (f32x4.add (local.get 2) (local.get 2)))))

  ;; w_1_11 — an entry of a table, whose index is in memory.
  (func (export "w_1_11") (param i32 i32) (result i64) (local v128)
    (local.set 2 (f32x4.mul
      (f32x4.convert_i32x4_s (v128.load offset=80 (local.get 1)))
      (f32x4.splat (f32.load offset=70000 (i32.shl (i32.load16_u offset=100 (local.get 0)) (i32.const 2))))))
    (i64.trunc_sat_f32_s (f32x4.extract_lane 1 (f32x4.add (local.get 2) (local.get 2)))))

  ;; w_1_12 — a constant address, whose sum with the offset is 104.
  (func (export "w_1_12") (param i32 i32) (result i64) (local v128)
    (local.set 2 (f32x4.mul
      (f32x4.convert_i32x4_s (v128.load offset=80 (local.get 1)))
      (f32x4.splat (f32.load offset=112 (i32.const -8)))))
    (i64.trunc_sat_f32_s (f32x4.extract_lane 1 (f32x4.add (local.get 2) (local.get 2))))))
