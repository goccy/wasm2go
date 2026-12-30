;; cg_far_loops.wat — loops that load twice from each address, the shape whose
;; address a fused loop keeps as a pointer. The memory has 2 GiB and a page,
;; so that an address of 2^31 is inside it.
(module
  (memory 32769)
  (func (export "poke") (param $p i32) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; sum — no store, so that its range check can be made before the loop.
  (func (export "sum") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))

  ;; store — a store in the loop, so that each load has its range check.
  (func (export "store") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p)))))
      (v128.store offset=1024 (local.get $q) (local.get $acc))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc))))
