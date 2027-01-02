;; memory64 loops whose entry knows how often they go around, which compare the
;; addresses of all iterations there (see "Counted loops" in
;; internal/codegen/emit_memcount.go), loops that look like them and must
;; compare in each iteration, and straight code in which a load compares for the
;; accesses after it. The memory starts at its 2-page minimum. The functions
;; are in the order TestMem64ReservationComparisons names them.
(module
  (memory i64 2 8)

  ;; do { s += *p; p += 8 } while (--n)
  (func (export "sum") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))

  ;; The same with a 32-bit counter.
  (func (export "sum32") (param $p i64) (param $n i32) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i32.ne (local.tee $n (i32.add (local.get $n) (i32.const -1))) (i32.const 0))))
    (local.get $s))

  ;; do { s += p[i] } while ((i += 24) != end): a step that is no power of two.
  (func (export "records") (param $p i64) (param $i i64) (param $end i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (i64.add (local.get $p) (local.get $i)))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 24))) (local.get $end))))
    (local.get $s))

  ;; The same with a 32-bit index that selects the address's stride of 4.
  (func (export "records32") (param $p i64) (param $i i32) (param $end i32) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 4)))
      (br_if $l (i32.ne (local.tee $i (i32.add (local.get $i) (i32.const 12))) (local.get $end))))
    (local.get $s))

  ;; for (i = 0; i != 16; i += 2) s += p[i+1] ^ p[i]: a known count, and two
  ;; loads, the higher one first.
  (func (export "pairs") (param $p i64) (result i64)
    (local $s i64) (local $i i64) (local $a i64)
    (loop $l
      (local.set $a (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 3))))
      (local.set $s (i64.add (local.get $s)
        (i64.xor (i64.load (i64.add (local.get $a) (i64.const 8))) (i64.load (local.get $a)))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 2))) (i64.const 16))))
    (local.get $s))

  ;; do { x = *p; s += x ^ x; if (i == n) s = p[1]; p += 2^32 } while (i++ != n):
  ;; gc drops the first load, and the second one's address is never below the
  ;; limit after the first iteration.
  (func (export "dropped") (param $p i64) (param $n i64) (result i64)
    (local $s i64) (local $i i64) (local $x i64)
    (loop $l
      (local.set $x (i64.load (local.get $p)))
      (local.set $s (i64.add (local.get $s) (i64.xor (local.get $x) (local.get $x))))
      (if (i64.eq (local.get $i) (local.get $n))
        (then (local.set $s (i64.load offset=8 (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 4294967296)))
      (local.set $x (local.get $i))
      (local.set $i (i64.add (local.get $i) (i64.const 1)))
      (br_if $l (i64.ne (local.get $x) (local.get $n))))
    (local.get $s))

  ;; do { s += *p; p += 8; if (*p == 0) break } while (--n): a second exit.
  (func (export "until") (param $p i64) (param $n i64) (result i64)
    (local $s i64) (local $x i64)
    (block $done
      (loop $l
        (local.set $x (i64.load (local.get $p)))
        (local.set $s (i64.add (local.get $s) (local.get $x)))
        (br_if $done (i64.eqz (local.get $x)))
        (local.set $p (i64.add (local.get $p) (i64.const 8)))
        (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0)))))
    (local.get $s))

  ;; do { s += *p; *q = n; p += 8 } while (--n): a store that is seen.
  (func (export "storing") (param $p i64) (param $n i64) (param $q i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (i64.store (local.get $q) (local.get $n))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))

  ;; do { s += 1 / *p; p += 8 } while (--n): a division that may trap first.
  (func (export "dividing") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.div_u (i64.const 1) (i64.load (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))

  ;; do { if (n == k) s = *p; p += 8 } while (--n): not in every iteration.
  (func (export "once") (param $p i64) (param $n i64) (param $k i64) (result i64)
    (local $s i64)
    (loop $l
      (if (i64.eq (local.get $n) (local.get $k))
        (then (local.set $s (i64.load (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))

  ;; do { s += *p; p -= 8 } while (--n): an address that goes down.
  (func (export "backwards") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.sub (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))

  ;; p[2] + p[0] * p[1]: one comparison, with the lowest address.
  (func (export "lowest") (param $p i64) (result i64)
    (i64.add
      (i64.load (i64.add (local.get $p) (i64.const 16)))
      (i64.mul (i64.load (local.get $p)) (i64.load (i64.add (local.get $p) (i64.const 8))))))

  ;; *(p + 2^30 + 2^32 - 16) + *p: p and p + 2^30 are never both below the limit.
  (func (export "far") (param $p i64) (result i64)
    (i64.add
      (i64.load offset=4294967280 (i64.add (local.get $p) (i64.const 1073741824)))
      (i64.load (local.get $p))))

  ;; s = p[1]; *q = s + 1; return s + p[0]: the store is seen where p[0] traps.
  (func (export "between") (param $p i64) (param $q i64) (result i64)
    (local $s i64)
    (local.set $s (i64.load (i64.add (local.get $p) (i64.const 8))))
    (i64.store (local.get $q) (i64.add (local.get $s) (i64.const 1)))
    (i64.add (local.get $s) (i64.load (local.get $p))))

  ;; p[1] = v; p[0] = v: the first store is seen where the second one traps.
  (func (export "stores") (param $p i64) (param $v i64)
    (i64.store (i64.add (local.get $p) (i64.const 8)) (local.get $v))
    (i64.store (local.get $p) (local.get $v)))

  ;; do { s += {p[1], p[0]}; p += 16 } while (--n); return s[0] + s[1]: loads of
  ;; a function with vectors, whose assembly has comparisons of its own.
  (func (export "vectors") (param $p i64) (param $n i64) (result i64)
    (local $s v128)
    (loop $l
      (local.set $s (i64x2.add (local.get $s)
        (i64x2.replace_lane 1
          (i64x2.splat (i64.load (i64.add (local.get $p) (i64.const 8))))
          (i64.load (local.get $p)))))
      (local.set $p (i64.add (local.get $p) (i64.const 16)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (i64.add (i64x2.extract_lane 0 (local.get $s)) (i64x2.extract_lane 1 (local.get $s))))

  ;; The same once, without a loop.
  (func (export "vector") (param $p i64) (result i64)
    (local $s v128)
    (local.set $s (i64x2.replace_lane 1
      (i64x2.splat (i64.load (i64.add (local.get $p) (i64.const 8))))
      (i64.load (local.get $p))))
    (i64.add (i64x2.extract_lane 0 (local.get $s)) (i64x2.extract_lane 1 (local.get $s))))

  ;; for (i = 0; i != 64; i += 8) { x = p[i]; s += x ^ x }: gc drops the loads.
  (func (export "dropped8") (param $p i64) (result i64)
    (local $s i64) (local $i i64) (local $x i64)
    (loop $l
      (local.set $x (i64.load (i64.add (local.get $p) (local.get $i))))
      (local.set $s (i64.add (local.get $s) (i64.xor (local.get $x) (local.get $x))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 8))) (i64.const 64))))
    (local.get $s))

  ;; s = *p; *q = 7; if (r > 524271) for (i = 0; i != 3; i++) s += r[i]: the loop
  ;; always traps, as memory has at most 524288 bytes, but the store is seen
  ;; unless the load before it traps.
  (func (export "past") (param $p i64) (param $q i64) (param $r i64) (result i64)
    (local $s i64) (local $i i64)
    (local.set $s (i64.load (local.get $p)))
    (i64.store (local.get $q) (i64.const 7))
    (if (i64.gt_u (local.get $r) (i64.const 524271))
      (then
        (loop $l
          (local.set $s (i64.add (local.get $s)
            (i64.load (i64.add (local.get $r) (i64.shl (local.get $i) (i64.const 3))))))
          (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 1))) (i64.const 3)))))
      (else (unreachable)))
    (local.get $s))

  ;; x = p[1]; s = x ^ x; s += p[0]; *q = 7: gc drops the first load, and the
  ;; store is seen unless that load's comparison traps.
  (func (export "droppedFirst") (param $p i64) (param $q i64) (result i64)
    (local $s i64) (local $x i64)
    (local.set $x (i64.load (i64.add (local.get $p) (i64.const 8))))
    (local.set $s (i64.add (i64.xor (local.get $x) (local.get $x)) (i64.load (local.get $p))))
    (i64.store (local.get $q) (i64.const 7))
    (local.get $s))

  ;; s = *p; *q = 7; for (i = 0; i != 65537; i++) s += q[i]: another loop that
  ;; always traps.
  (func (export "tooMany") (param $p i64) (param $q i64) (result i64)
    (local $s i64) (local $i i64)
    (local.set $s (i64.load (local.get $p)))
    (i64.store (local.get $q) (i64.const 7))
    (loop $l
      (local.set $s (i64.add (local.get $s)
        (i64.load (i64.add (local.get $q) (i64.shl (local.get $i) (i64.const 3))))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 1))) (i64.const 65537))))
    (local.get $s))

  ;; s = *p; *q = 7; if (n > 65536) do { s += *q; q += 8 } while (n-- != 0): the
  ;; same with a count that the code before the loop has compared.
  (func (export "tooManyFor") (param $p i64) (param $q i64) (param $n i64) (result i64)
    (local $s i64) (local $x i64)
    (local.set $s (i64.load (local.get $p)))
    (i64.store (local.get $q) (i64.const 7))
    (if (i64.gt_u (local.get $n) (i64.const 65536))
      (then
        (loop $l
          (local.set $s (i64.add (local.get $s) (i64.load (local.get $q))))
          (local.set $q (i64.add (local.get $q) (i64.const 8)))
          (local.set $x (local.get $n))
          (local.set $n (i64.sub (local.get $n) (i64.const 1)))
          (br_if $l (i64.ne (local.get $x) (i64.const 0)))))
      (else (unreachable)))
    (local.get $s))

  ;; s = *p; *q = 7; and the bytes from -1 to 4: the same with the largest
  ;; address that there is.
  (func (export "fromLargest") (param $p i64) (param $q i64) (result i64)
    (local $s i64) (local $i i64)
    (local.set $s (i64.load (local.get $p)))
    (i64.store (local.get $q) (i64.const 7))
    (local.set $i (i64.const -1))
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (local.get $i))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 1))) (i64.const 5))))
    (local.get $s))

  ;; The sum of 524288 bytes, as many as memory has at most.
  (func (export "allBytes") (param $p i64) (result i64)
    (local $s i64) (local $i i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load8_u (i64.add (local.get $p) (local.get $i)))))
      (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 1))) (i64.const 524288))))
    (local.get $s))

  (func (export "load") (param $p i64) (result i64) (i64.load (local.get $p)))
  (func (export "store") (param $p i64) (param $v i64) (i64.store (local.get $p) (local.get $v)))
  (func (export "grow") (param $n i64) (result i64) (memory.grow (local.get $n)))
)
