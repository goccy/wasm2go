;; cg_far_offset.wat — accesses whose offset, or whose constant address plus
;; offset, is 2^31 or more. No instruction set takes such a constant as a
;; signed 32-bit immediate. The memory has 2 GiB and a page, so that they are
;; inside it.
(module
  (memory (export "memory") 32769)
  ;; Eight times 2.0.
  (data (i32.const 0) "\00\00\00\40\00\00\00\40\00\00\00\40\00\00\00\40\00\00\00\40\00\00\00\40\00\00\00\40\00\00\00\40")

  ;; w_1_0 — a store fused with the value it stores, 2.0 * 2.0.
  (func (export "w_1_0") (param i32 i32) (result i64)
    (v128.store offset=0x80000000 (i32.add (local.get 0) (local.get 1))
      (f32x4.mul (v128.load (local.get 0)) (v128.load offset=16 (local.get 0))))
    (i64.load32_u offset=0x80000000 (local.get 0)))

  ;; w_1_1 — a load of one lane, fused with the vector it goes into.
  (func (export "w_1_1") (param i32 i32) (result i64)
    (i64.extend_i32_u (i32x4.extract_lane 1
      (v128.load32_lane offset=0x80000000 1 (i32.add (local.get 0) (local.get 1))
        (f32x4.add (v128.load (local.get 0)) (v128.load offset=16 (local.get 0)))))))

  ;; w_1_2 — a load fused with the operation on it, 4.0 + 2.0 * 2.0.
  (func (export "w_1_2") (param i32 i32) (result i64)
    (v128.store offset=32 (local.get 0)
      (f32x4.add (v128.load offset=0x80000000 (local.get 0))
        (f32x4.mul (v128.load (local.get 0)) (v128.load offset=16 (local.get 0)))))
    (i64.load32_u offset=32 (local.get 0)))

  ;; w_1_3 — a store at the end of 4 GiB, which is outside the memory.
  (func (export "w_1_3") (param i32 i32) (result i64)
    (v128.store offset=0xfffffff8 (i32.add (local.get 0) (local.get 1))
      (f32x4.mul (v128.load (local.get 0)) (v128.load offset=16 (local.get 0))))
    (i64.const 0))

  ;; w_1_4 — a constant address.
  (func (export "w_1_4") (param i32 i32) (result i64)
    (i32.store offset=0x7ffffff0 (i32.const 32) (local.get 0))
    (i32.store offset=0x80000000 (i32.const 24) (i32.const 7))
    (i64.extend_i32_u (i32.add (i32.load offset=0x7ffffff0 (i32.const 40)) (i32.load offset=16 (i32.const -2147483648)))))

  ;; w_1_5 — a constant address and an offset with a sum of 2^32, which is
  ;; not the address 0.
  (func (export "w_1_5") (param i32 i32) (result i64)
    (i64.load32_u offset=0x80000000 (i32.const 0x80000000))))
