;; memory64 loops that walk out of the reservation, 4 GiB at a step, past a
;; load gc deletes or moves, to a store. Every one traps; see
;; TestMem64LoopDeadLoad.
(module
  (memory i64 2 8)

  ;; do { x = *a; t += x ^ x; if (++i == n) *a = v; a += 2^32 } while (i < n):
  ;; the load's result is of no use, which gc finds; the store, in a branch,
  ;; must be checked all the same.
  (func (export "deadload") (param $p i64) (param $n i64) (param $v i64) (result i64)
    (local $i i64) (local $a i64) (local $x i64) (local $t i64)
    (loop $l
      (local.set $a (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 32))))
      (local.set $x (i64.load (local.get $a)))
      (local.set $t (i64.add (local.get $t) (i64.xor (local.get $x) (local.get $x))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (if (i64.eq (local.get $i) (local.get $n))
        (then (i64.store (local.get $a) (local.get $v))))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $t))

  ;; The same walk with a store of the value just loaded, which gc drops.
  (func (export "selfstore") (param $p i64) (param $n i64) (param $v i64)
    (local $i i64) (local $a i64)
    (loop $l
      (local.set $a (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 32))))
      (i64.store (local.get $a) (i64.load (local.get $a)))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (if (i64.eq (local.get $i) (local.get $n))
        (then (i64.store (local.get $a) (local.get $v))))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n)))))

  ;; The same walk with a load whose result one branch alone uses.
  (func (export "sunkload") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $a i64) (local $x i64) (local $t i64)
    (loop $l
      (local.set $a (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 32))))
      (local.set $x (i64.load (local.get $a)))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (if (i64.eq (local.get $i) (local.get $n))
        (then (local.set $t (local.get $x))))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $t))
)
