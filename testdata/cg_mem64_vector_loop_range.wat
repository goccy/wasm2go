;; cg_mem64_vector_loop_range.wat — memory64 vector loops whose pointers start
;; or end near 2^64, or run past the end of memory.
(module
  (memory (export "memory") i64 1 1)
  (func (export "poke") (param $p i64) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; floor — runs until n is not above 1, and at least once.
  (func (export "floor") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 32)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 1))) (i32.const 1))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; floor_wide — the same with a counter of 64 bits.
  (func (export "floor_wide") (param $p i64) (param $n i64) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 32)))
      (br_if $l (i64.gt_s (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 1))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; zero — runs until n is 0, and at least once.
  (func (export "zero") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; zero_wide — the same with a counter of 64 bits.
  (func (export "zero_wide") (param $p i64) (param $n i64) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load offset=16 (local.get $p)) (v128.load offset=32 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 48)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; ahead — every address is a constant past the pointer, which may start
  ;; below 0.
  (func (export "ahead") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i64.add (local.get $p) (i64.const 16)))
          (v128.load32_splat (i64.add (local.get $p) (i64.const 32))))))
      (local.set $p (i64.add (local.get $p) (i64.const 48)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 1))) (i32.const 1))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; head — runs while n is not 0, with a store.
  (func (export "head") (param $p i64) (param $q i64) (param $n i32) (result i32)
    (local $acc v128)
    (block $exit
      (loop $l
        (br_if $exit (i32.eqz (local.get $n)))
        (local.set $acc (i32x4.add (local.get $acc)
          (i32x4.mul (v128.load offset=32 (i64.add (local.get $p) (i64.const 16)))
            (v128.load (i64.add (local.get $p) (i64.const 32))))))
        (v128.store (local.get $q) (local.get $acc))
        (local.set $p (i64.add (local.get $p) (i64.const 48)))
        (local.set $q (i64.add (local.get $q) (i64.const 16)))
        (local.set $n (i32.sub (local.get $n) (i32.const 1)))
        (br $l)))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; down — the pointer decreases, and may go below 0.
  (func (export "down") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (i64.add (local.get $p) (i64.const 48)))
          (v128.load32_splat (i64.add (local.get $p) (i64.const 32))))))
      (local.set $p (i64.add (local.get $p) (i64.const -32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; rows — two loads at constants past an address that each iteration computes.
  (func (export "rows") (param $p i64) (param $d i64) (param $n i32) (result i32)
    (local $acc v128) (local $q i64)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc) (v128.load (local.get $p))))
      (local.set $q (i64.add (local.get $p) (local.get $d)))
      (local.set $acc (i32x4.add
        (i32x4.add (local.get $acc) (v128.load (i64.add (local.get $q) (i64.const 48))))
        (v128.load (i64.add (local.get $q) (i64.const 16)))))
      (local.set $p (i64.add (local.get $p) (i64.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; still — one of the pointers does not advance.
  (func (export "still") (param $p i64) (param $q i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $q)))))
      (local.set $p (i64.add (local.get $p) (i64.const 1)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 1))) (i32.const 1))))
    (i32x4.extract_lane 0 (local.get $acc))))
