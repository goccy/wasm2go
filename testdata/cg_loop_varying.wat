;; cg_loop_varying.wat — vector loops that use, besides the pointer they
;; advance, a value computed from what the loop changes: the value of each
;; iteration, not of the first one.
(module
  (memory (export "memory") 1 1)
  (func (export "poke") (param $p i32) (param $v i32)
    (i32.store (local.get $p) (local.get $v)))

  ;; nshl — an address computed from the counter.
  (func (export "nshl") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (local.get $p)))
        (v128.load (i32.shl (local.get $n) (i32.const 4)))))
      (local.set $p (i32.add (local.get $p) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; pshl — an address computed from the pointer.
  (func (export "pshl") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (local.get $p)))
        (v128.load (i32.shl (local.get $p) (i32.const 1)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; pand — an address computed from the pointer.
  (func (export "pand") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (local.get $p)))
        (v128.load (i32.and (local.get $p) (i32.const -64)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; nsub — an address that goes up as the counter goes down.
  (func (export "nsub") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (local.get $p)))
        (v128.load (i32.sub (i32.const 512) (local.get $n)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; nsplat — a vector of the counter.
  (func (export "nsplat") (param $p i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (local.get $p)))
        (i32x4.splat (local.get $n))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; index — the address is a base plus an index that advances, which another
  ;; address uses in another way.
  (func (export "index") (param $p i32) (param $n i32) (result i32)
    (local $acc v128) (local $i i32)
    (loop $l
      (local.set $acc (i32x4.add (i32x4.add (local.get $acc) (v128.load (i32.add (local.get $p) (local.get $i))))
        (v128.load (i32.shl (local.get $i) (i32.const 1)))))
      (local.set $i (i32.add (local.get $i) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc)))
  ;; plain — every address advances by a constant, so the loop is fused.
  (func (export "plain") (param $p i32) (param $q i32) (param $n i32) (result i32)
    (local $acc v128)
    (loop $l
      (local.set $acc (i32x4.add (local.get $acc)
        (i32x4.mul (v128.load (local.get $p)) (v128.load (local.get $q)))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (local.set $q (i32.add (local.get $q) (i32.const 32)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32x4.extract_lane 0 (local.get $acc))))
