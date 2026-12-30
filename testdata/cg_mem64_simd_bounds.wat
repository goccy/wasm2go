;; cg_mem64_simd_bounds.wat — vector accesses of a memory64 whose addresses are
;; so close to 2^64 that the end of the access wraps to the start of memory.
;; They trap, as every access outside of memory does. The functions with an $o
;; store what they compute there, which fuses their loads with the store.
(module
  (memory (export "memory") i64 1 1)
  (func (export "poke") (param $p i64) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; one — a single load.
  (func (export "one") (param $p i64) (result i32)
    (i32x4.extract_lane 0 (v128.load offset=16 (local.get $p))))
  ;; far — an offset that an address cannot reach memory from.
  (func (export "far") (param $p i64) (result i32)
    (i32x4.extract_lane 0 (v128.load offset=0xfffffffffffffff0 (local.get $p))))
  ;; group — two loads that share a range test, the first one at the lower
  ;; address.
  (func (export "group") (param $p i64) (result i32)
    (i32.add
      (i32x4.extract_lane 0 (v128.load (local.get $p)))
      (i32x4.extract_lane 0 (v128.load offset=16 (local.get $p)))))
  ;; back, back_fused — two loads that share a range test, the first one at the
  ;; higher address operand.
  (func (export "back") (param $p i64) (result i32)
    (i32.add
      (i32x4.extract_lane 0 (v128.load (i64.add (local.get $p) (i64.const 48))))
      (i32x4.extract_lane 0 (v128.load offset=16 (local.get $p)))))
  (func (export "back_fused") (param $p i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add
      (v128.load (i64.add (local.get $p) (i64.const 48)))
      (v128.load offset=16 (local.get $p))))
    (i32x4.extract_lane 0 (v128.load (local.get $o))))
  ;; past — two loads that share a range test, at addresses past $p.
  (func (export "past") (param $p i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add
      (v128.load (i64.add (local.get $p) (i64.const 16)))
      (v128.load (i64.add (local.get $p) (i64.const 32)))))
    (i32x4.extract_lane 0 (v128.load (local.get $o))))
  ;; page, wide — an offset too long for an immediate of arm64, and one past 32
  ;; bits.
  (func (export "page") (param $p i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add (v128.load offset=8192 (local.get $p)) (v128.load (i64.const 64))))
    (i32x4.extract_lane 0 (v128.load (local.get $o))))
  (func (export "wide") (param $p i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add (v128.load offset=0x100000000 (local.get $p)) (v128.load (i64.const 64))))
    (i32x4.extract_lane 0 (v128.load (local.get $o))))
  ;; narrow — loads of fewer than 16 bytes.
  (func (export "narrow") (param $p i64) (param $q i64) (param $r i64) (param $s i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add
      (i32x4.add (v128.load32_splat (local.get $p)) (v128.load64_zero (local.get $q)))
      (i32x4.add (v128.load16x4_u (local.get $r)) (v128.load32_zero offset=8 (local.get $s)))))
    (i32x4.extract_lane 0 (v128.load (local.get $o))))
  ;; lane — a load into a lane.
  (func (export "lane") (param $p i64) (param $o i64) (result i32)
    (v128.store (local.get $o) (i32x4.add
      (v128.load32_lane offset=8 1 (local.get $p) (v128.load (i64.const 64)))
      (v128.load (i64.const 80))))
    (i32x4.extract_lane 1 (v128.load (local.get $o))))
  ;; store — a store that may leave memory.
  (func (export "store") (param $p i64) (param $o i64) (result i32)
    (v128.store offset=16 (local.get $p) (i32x4.add (v128.load (i64.const 64)) (v128.load (i64.const 80))))
    (i32x4.extract_lane 0 (v128.load (local.get $o)))))
