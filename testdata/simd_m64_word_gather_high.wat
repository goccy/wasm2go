;; simd_m64_word_gather_high.wat — an f16-style word gather on a memory64
;; whose word load has a static offset above 4 GiB: one i64 load of four
;; u16 indexes feeds four f32 lookups in an f16->f32 table at 4096 that
;; fill a v128. The fused region reads the word's offset from the generated
;; code's table of large constants.
(module
  (memory i64 0x10006 0x30000)
  ;; init(): writes the whole table (each entry 1.0; the caller then writes
  ;; the f16 conversion into it), as a guest initializes its f16 table.
  (func (export "init")
    (local $p i64) (local $q i64)
    (local.set $p (i64.const 4096))
    (local.set $q (i64.const -65536))
    (loop $L
      (f32.store (local.get $p) (f32.const 1))
      (local.set $p (i64.add (local.get $p) (i64.const 4)))
      (local.set $q (i64.add (local.get $q) (i64.const 1)))
      (br_if $L (i64.ne (local.get $q) (i64.const 0)))))
  ;; gather(src, dst): dst[k] = table[word >> 16k & 0xffff] * dst[4 + k],
  ;; the word at src + 0x100000008.
  (func (export "gather") (param $src i64) (param $dst i64)
    (local $w i64) (local $v v128)
    (local.set $w (i64.load offset=0x100000008 (local.get $src)))
    (local.set $v (v128.load32_zero offset=4096 (i64.shl (i64.and (local.get $w) (i64.const 0xffff)) (i64.const 2))))
    (local.set $v (v128.load32_lane 1 (i64.add (i64.and (i64.shr_s (local.get $w) (i64.const 14)) (i64.const 0x3fffc)) (i64.const 4096)) (local.get $v)))
    (local.set $v (v128.load32_lane 2 (i64.add (i64.and (i64.shr_s (local.get $w) (i64.const 30)) (i64.const 0x3fffc)) (i64.const 4096)) (local.get $v)))
    (local.set $v (v128.load32_lane 3 (i64.add (i64.and (i64.shr_s (local.get $w) (i64.const 46)) (i64.const 0x3fffc)) (i64.const 4096)) (local.get $v)))
    (v128.store (local.get $dst) (f32x4.mul (local.get $v) (v128.load offset=16 (local.get $dst)))))
  (func (export "settable") (param $i i64) (param $x f32)
    (f32.store offset=4096 (i64.shl (local.get $i) (i64.const 2)) (local.get $x)))
  (func (export "setword") (param $a i64) (param $x i64) (i64.store (local.get $a) (local.get $x)))
  (func (export "setf") (param $a i64) (param $x f32) (f32.store (local.get $a) (local.get $x)))
  (func (export "getf") (param $a i64) (result f32) (f32.load (local.get $a))))
