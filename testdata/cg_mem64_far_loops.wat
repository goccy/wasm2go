;; cg_mem64_far_loops.wat — memory64 loops whose loads end more than 2^31 past
;; the address that advances, as cg_far_loops.wat. The memory has 2 GiB and a
;; page.
(module
  (memory i64 32769 32769)
  (func (export "poke") (param $p i64) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; floor — runs until n is not above 1, and at least once.
  (func (export "floor") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load offset=0x7ffffff8 (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 16)))
      (br_if $l (i32.gt_s (local.tee $n (i32.sub (local.get $n) (i32.const 1))) (i32.const 1))))
    (i32x4.extract_lane 0 (local.get $acc)))

  ;; head — runs while n is not below 4.
  (func (export "head") (param $p i64) (param $n i32) (result i32)
    (local $acc v128)
    (block $exit
      (loop $l
        (br_if $exit (i32.lt_u (local.get $n) (i32.const 4)))
        (local.set $acc (i32x4.add (local.get $acc)
          (i32x4.mul (v128.load offset=0x7ffffff8 (local.get $p)) (v128.load offset=16 (local.get $p)))))
        (v128.store offset=0x400 (local.get $p) (local.get $acc))
        (local.set $p (i64.add (local.get $p) (i64.const 16)))
        (local.set $n (i32.sub (local.get $n) (i32.const 4)))
        (br $l)))
    (i32x4.extract_lane 0 (local.get $acc))))
