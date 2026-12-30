;; cg_loop_range.wat — loops that are fused as whole, whose addresses may wrap
;; at 2^32 to small ones. The memory is the largest one whose loops are fused,
;; 2^32 - 2^17 bytes.
(module
  (memory (export "memory") 65534 65534)
  (func (export "poke") (param $p i32) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; ahead — every address is a constant past the pointer.
  (func (export "ahead") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i32.add (local.get $p) (i32.const 16)))
          (v128.load32_splat (i32.add (local.get $p) (i32.const 32))))))
      (local.set $p (i32.add (local.get $p) (i32.const 48)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; ahead_store — the same with a store, so that each load has its range test.
  (func (export "ahead_store") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i32.add (local.get $p) (i32.const 16)))
          (v128.load32_splat (i32.add (local.get $p) (i32.const 32))))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 48)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; gap — the second address may wrap while the first one is inside the
  ;; memory: with the last 16 bytes for the first load, it is 0.
  (func (export "gap") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (local.get $p))
          (v128.load32_splat (i32.add (local.get $p) (i32.const 0x20010))))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; group — two loads share a range test, and one at the pointer itself
  ;; follows them.
  (func (export "group") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (i32x4.add
            (v128.load (i32.add (local.get $p) (i32.const 48)))
            (v128.load (i32.add (local.get $p) (i32.const 32))))
          (v128.load32_splat (local.get $p)))))
      (v128.store (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 64)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc))))
