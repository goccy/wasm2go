;; simd_scale_table.wat — a loop over blocks whose scale is an f32 table
;; entry the block's u16 names: table[u16(p)] * f32(s) splats onto a v128
;; product. The table (at 65536) holds whatever the module stores into it;
;; it is no f16 conversion table. A second loop scales the value of the
;; iteration before.
(module
  (memory (export "mem") 8)
  (func (export "settable") (param $i i32) (param $x f32)
    (f32.store offset=65536 (i32.shl (local.get $i) (i32.const 2)) (local.get $x)))
  (func (export "set16") (param $a i32) (param $x i32) (i32.store16 (local.get $a) (local.get $x)))
  (func (export "setf") (param $a i32) (param $x f32) (f32.store (local.get $a) (local.get $x)))
  (func (export "getf") (param $a i32) (result f32) (f32.load (local.get $a)))
  ;; dot(p, q, n, out, s): out = sum over n blocks of v128(q) *
  ;; splat(table[u16(p)] * f32(s)), p and q stepping 2 and 16 bytes.
  (func (export "dot") (param $p i32) (param $q i32) (param $n i32) (param $out i32) (param $s i32)
    (local $acc v128) (local $i i32)
    (local.set $i (local.get $n))
    (block $exit
      (br_if $exit (i32.eqz (local.get $n)))
      (loop $l
        (local.set $acc
          (f32x4.add (local.get $acc)
            (f32x4.mul (v128.load (local.get $q))
              (f32x4.splat
                (f32.mul
                  (f32.load offset=65536 (i32.shl (i32.load16_u (local.get $p)) (i32.const 2)))
                  (f32.load (local.get $s)))))))
        (local.set $p (i32.add (local.get $p) (i32.const 2)))
        (local.set $q (i32.add (local.get $q) (i32.const 16)))
        (local.set $i (i32.sub (local.get $i) (i32.const 1)))
        (br_if $l (local.get $i))))
    (v128.store (local.get $out) (local.get $acc)))
  ;; horner(q, n, out, s): out = the polynomial in f32(s) whose n
  ;; coefficients are the v128s from q on.
  (func (export "horner") (param $q i32) (param $n i32) (param $out i32) (param $s i32)
    (local $acc v128)
    (loop $l
      (local.set $acc
        (f32x4.add (v128.load (local.get $q))
          (f32x4.mul (local.get $acc) (f32x4.splat (f32.load (local.get $s))))))
      (local.set $q (i32.add (local.get $q) (i32.const 16)))
      (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (v128.store (local.get $out) (local.get $acc))))
