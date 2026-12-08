;; memory64 loops: accesses whose loop's entry edges check their first
;; address and whose later addresses the reservation's guard pages catch
;; (see "Loop entry checks" in internal/codegen/emit_memloop.go), and
;; accesses that keep a check of their own in every iteration. The memory
;; starts at its 2-page minimum. The functions are in the order
;; TestMem64LoopEntryChecksPlacement names them.
(module
  (memory i64 2 8)

  ;; do { p[i] = i + 1; i++ } while (i < n): a store whose address
  ;; advances by one each iteration.
  (func (export "fill") (param $p i64) (param $n i64)
    (local $i i64)
    (loop $l
      (i64.store8 (i64.add (local.get $p) (local.get $i)) (i64.add (local.get $i) (i64.const 1)))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n)))))

  ;; do { s += p[i]; i++ } while (i < n)
  (func (export "sum8") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; do { s += *(u64 *)(p + i*8); i++ } while (i < n): a scaled index.
  (func (export "sum64") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s)
        (i64.load (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 3))))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; do { s += *(p - 8 + 8); p += 65536 } while (--n): a pointer that
  ;; advances a page each iteration, less a constant, plus a static offset.
  (func (export "pages") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s)
        (i64.load8_u offset=8 (i64.sub (local.get $p) (i64.const 8)))))
      (local.set $p (i64.add (local.get $p) (i64.const 65536)))
      (local.set $n (i64.sub (local.get $n) (i64.const 1)))
      (br_if $l (i64.ne (local.get $n) (i64.const 0))))
    (local.get $s))

  ;; do { q[0] = i + 1; s += p[i]; i++ } while (i < n): a store runs
  ;; before the load in the first iteration, so the load keeps its check
  ;; and the store has happened when the load traps. The store's address
  ;; does not move: the entry edges check it.
  (func (export "storefirst") (param $p i64) (param $q i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (i64.store8 (local.get $q) (i64.add (local.get $i) (i64.const 1)))
      (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; do { s += p[i]; q[0] = i + 1; i++ } while (i < n): the load runs
  ;; first, so the entry edges check it and a trap at the first iteration
  ;; comes before the store.
  (func (export "loadfirst") (param $p i64) (param $q i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
      (i64.store8 (local.get $q) (i64.add (local.get $i) (i64.const 1)))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; while (i < n) { s += p[i]; i++ }: the exit test runs before the load,
  ;; which no iteration reaches when n is 0, so it keeps its check.
  (func (export "sum8while") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (block $done
      (loop $l
        (br_if $done (i64.ge_u (local.get $i) (local.get $n)))
        (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
        (local.set $i (i64.add (local.get $i) (i64.const 1)))
        (br $l)))
    (local.get $s))

  ;; do { s += *p; p += 2^33 } while (--n): one step goes past the guard
  ;; pages, so the load keeps its check.
  (func (export "farstride") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 8589934592)))
      (local.set $n (i64.sub (local.get $n) (i64.const 1)))
      (br_if $l (i64.ne (local.get $n) (i64.const 0))))
    (local.get $s))

  ;; do { s += *p; p-- } while (--n): the address moves down and may wrap
  ;; below 0, so the load keeps its check.
  (func (export "down") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (local.get $p))))
      (local.set $p (i64.sub (local.get $p) (i64.const 1)))
      (local.set $n (i64.sub (local.get $n) (i64.const 1)))
      (br_if $l (i64.ne (local.get $n) (i64.const 0))))
    (local.get $s))

  ;; do { if (i == k) s += p[i << 20]; i++ } while (i < n): the load does
  ;; not run every iteration, and between two of its runs the address
  ;; could pass the guard pages, so it keeps its check.
  (func (export "sometimes") (param $p i64) (param $k i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (if (i64.eq (local.get $i) (local.get $k))
        (then
          (local.set $s (i64.add (local.get $s)
            (i64.load8_u (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 20))))))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; do { s += p[i]; if (i == 0) memory.grow(1); i++ } while (i < n):
  ;; memory grows inside the loop, and the load reaches the pages it adds.
  (func (export "growing") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
      (if (i64.eqz (local.get $i))
        (then (drop (memory.grow (i64.const 1)))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; do { x = i is even ? i*3 : i+7; s += x + p[i]; i++ } while (i < n):
  ;; a branch between the loop's header and the load, with no side effect
  ;; on either arm.
  (func (export "branchy") (param $p i64) (param $n i64) (result i64)
    (local $i i64) (local $s i64) (local $x i64)
    (loop $l
      (if (i64.eqz (i64.and (local.get $i) (i64.const 1)))
        (then (local.set $x (i64.mul (local.get $i) (i64.const 3))))
        (else (local.set $x (i64.add (local.get $i) (i64.const 7)))))
      (local.set $s (i64.add (local.get $s)
        (i64.add (local.get $x) (i64.load8_u (i64.add (local.get $p) (local.get $i))))))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.lt_u (local.get $i) (local.get $n))))
    (local.get $s))

  ;; for r < rows { row = p + r*w; c = 0; do { s += row[c]; c++ } while
  ;; (c < w) }: the inner loop's entry edge, inside the outer loop, checks
  ;; where each row starts. (A row's start computed inside the inner loop
  ;; would be a value of the inner loop, which keeps its check; optimizing
  ;; compilers move such a computation out of the loop.)
  (func (export "rows") (param $p i64) (param $w i64) (param $rows i64) (result i64)
    (local $r i64) (local $c i64) (local $s i64) (local $row i64)
    (block $done
      (loop $outer
        (br_if $done (i64.ge_u (local.get $r) (local.get $rows)))
        (local.set $row (i64.add (local.get $p) (i64.mul (local.get $r) (local.get $w))))
        (local.set $c (i64.const 0))
        (loop $inner
          (local.set $s (i64.add (local.get $s)
            (i64.load8_u (i64.add (local.get $row) (local.get $c)))))
          (local.set $c (i64.add (local.get $c) (i64.const 1)))
          (br_if $inner (i64.lt_u (local.get $c) (local.get $w))))
        (local.set $r (i64.add (local.get $r) (i64.const 1)))
        (br $outer)))
    (local.get $s))

  (func (export "load8") (param i64) (result i32) (i32.load8_u (local.get 0)))
  (func (export "size") (result i64) (memory.size))
  (func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))
